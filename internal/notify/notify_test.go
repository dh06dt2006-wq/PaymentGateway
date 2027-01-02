package notify

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

type bench struct {
	*testing.T
	*Service
	ctx context.Context
	db  *pgxpool.Pool
	id  int64
}

func newBench(t *testing.T) *bench {
	b := &bench{T: t, ctx: store.System(context.Background()), db: testdb.New(t)}
	b.Service = New(b.db, secret.LocalBox(secret.NewKeyring("k1")), true, slog.New(slog.DiscardHandler))
	b.must(b.db.QueryRow(b.ctx, `INSERT INTO merchants (code, name) VALUES ('a','A') RETURNING id`).Scan(&b.id))
	return b
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sql(q string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.ctx, q, args...)
	b.must(err)
}

func (b *bench) val(q string, args ...any) (v string) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `SELECT coalesce((`+q+`)::text,'')`, args...).Scan(&v))
	return v
}

// site nối một website có khoá ký riêng.
func (b *bench) site(url string) (id int64) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `INSERT INTO connections (merchant_id, site, name, platform, webhook_url, webhook_secret, created_by) VALUES ($1,$2,'S','x',$2,'-','x') RETURNING id`, b.id, url).Scan(&id))
	enc, err := b.box.Seal(b.ctx, b.db, b.id, "whsec_site", ConnectionAAD(id))
	b.must(err)
	b.sql(`UPDATE connections SET webhook_secret=$2 WHERE id=$1`, id, enc)
	return id
}

func TestDatabaseFaults(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s, by := b.Service, audit.CLI
	var got atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Event-Id") != "" && len(body) > 0 {
			got.Add(1)
		}
	}))
	defer srv.Close()
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		sec, err := s.SetURL(ctx, by, b.id, srv.URL)
		if err == nil && sec == "" {
			t.Error("lần đầu phải trả khoá ký")
		}
		return err
	})
	if sec, err := s.SetURL(b.ctx, by, b.id, srv.URL); sec != "" || err != nil || b.val(`SELECT count(*) FROM audit_logs`) != "1" {
		t.Error("đặt lại đúng URL cũ thì không có gì đổi", sec, err)
	}
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := s.ReplaceSecret(ctx, by, b.id); return err })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		if e, err := s.Endpoint(ctx, b.id); err != nil || e.URL != srv.URL || e.OldUntil == nil {
			return errors.Join(err, errors.New("thiếu khoá cũ"))
		}
		return nil
	})
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return s.Ping(ctx, by, b.id) })
	site := b.site(srv.URL)
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error { return Enqueue(ctx, tx, b.id, site, 0, "x", 1) })
	})
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		b.sql(`UPDATE outbox SET delivered_at=NULL, attempts=0, next_attempt_at=now()`)
		n, err := s.Deliver(ctx)
		if err == nil && n != 3 {
			t.Error("số tin", n)
		}
		return err
	})
	if n := b.val(`SELECT count(*) FROM outbox WHERE delivered_at IS NOT NULL AND last_error=''`); n != "3" || got.Load() < 3 {
		t.Error(n, got.Load())
	}
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := s.List(ctx, b.id, 0, false, 0, 10); return err })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := s.DeadCount(ctx, b.id); return err })
	b.sql(`UPDATE outbox SET delivered_at=NULL, attempts=$1`, MaxAttempts)
	ds, err := s.List(b.ctx, b.id, 0, true, 0, 10)
	b.must(err)
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return s.Retry(ctx, by, b.id, ds[0].ID) })

	// Đổi khoá của merchant: kiểm tra chỉ đếm, chạy thật thì mọi khoá ký đều mở được bằng khoá mới.
	b.must(s.box.Replace(b.ctx, b.db, b.id))
	for _, dry := range []bool{true, false} {
		testdb.Retry(t, b.ctx, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
				if n, err := Reseal(ctx, tx, s.box, b.id, dry); err != nil || n != 2 {
					return errors.Join(err, errors.New("phải có hai mục"))
				}
				return nil
			})
		})
	}
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return s.DropOldSecret(ctx, by, b.id) })
	b.must(pgx.BeginFunc(b.ctx, b.db, func(tx pgx.Tx) error {
		if n, err := Reseal(b.ctx, tx, s.box, b.id, false); err != nil || n != 0 {
			t.Error("đã xong mà vẫn còn", n, err)
		}
		return nil
	}))
}

func TestRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s, by := b.Service, audit.CLI
	refused := func(err error, want string) {
		t.Helper()
		var e Error
		if !errors.As(err, &e) || !strings.Contains(e.Error(), want) {
			t.Errorf("%v, muốn %q", err, want)
		}
	}
	strict := New(b.db, s.box, false, s.log)
	for _, bad := range []string{"x", "ftp://x.vn", "https://u:p@x.vn/", "https://x.vn/" + strings.Repeat("a", 1000)} {
		_, err := s.SetURL(b.ctx, by, b.id, bad)
		refused(err, "http(s) đầy đủ")
		_, err = strict.SetURL(b.ctx, by, b.id, bad)
		refused(err, "https đầy đủ")
	}
	_, err := strict.SetURL(b.ctx, by, b.id, "http://x.vn")
	refused(err, "https đầy đủ")
	refused(s.Ping(b.ctx, by, b.id), "Cần đặt URL")
	refused(s.Retry(b.ctx, by, b.id, 99), "không còn")
	if err := pgx.BeginFunc(b.ctx, b.db, func(tx pgx.Tx) error { return Enqueue(b.ctx, tx, b.id, 0, 0, "x", func() {}) }); err == nil {
		t.Error("nội dung không ghi ra JSON được phải báo lỗi để transaction dừng lại")
	}

	// Khoá ký hỏng trong database: lệnh kiểm tra phải chỉ ra đúng chỗ.
	check := func(want string) {
		t.Helper()
		err := pgx.BeginFunc(b.ctx, b.db, func(tx pgx.Tx) error { _, err := Reseal(b.ctx, tx, s.box, 0, true); return err })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, muốn %q", err, want)
		}
	}
	id := b.site("https://x.vn")
	b.sql(`UPDATE connections SET webhook_secret='hỏng' WHERE id=$1`, id)
	check("khoá webhook của kết nối")
	b.sql(`UPDATE merchants SET webhook_secret='hỏng'`)
	check("khoá webhook của merchant")
}

// Mỗi kiểu hỏng khi gửi được ghi lại bằng câu merchant hiểu, không kèm chi tiết bên trong.
func TestSendErrors(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.Service
	s.client.Timeout = 100 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cham":
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case "/dut":
			panic(http.ErrAbortHandler)
		case "/500":
			http.Error(w, "chuyện nội bộ", 500)
		}
	}))
	defer srv.Close()
	defer close(release)
	_, err := s.SetURL(b.ctx, audit.CLI, b.id, srv.URL)
	b.must(err)
	b.must(s.Ping(b.ctx, audit.CLI, b.id))
	for url, want := range map[string]string{
		srv.URL + "/cham": "quá thời gian chờ", srv.URL + "/dut": "không kết nối được", srv.URL + "/500": "máy chủ trả HTTP 500",
		"http://\x7f": "URL không hợp lệ", srv.URL: "",
	} {
		b.sql(`UPDATE merchants SET webhook_url=$1`, url)
		b.sql(`UPDATE outbox SET attempts=0, next_attempt_at=now(), delivered_at=NULL`)
		if n, err := s.Deliver(b.ctx); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if got := b.val(`SELECT last_error FROM outbox`); got != want {
			t.Errorf("%s: %q", url, got)
		}
	}
	strict := New(b.db, s.box, false, s.log)
	b.sql(`UPDATE merchants SET webhook_url=$1`, srv.URL)
	b.sql(`UPDATE outbox SET next_attempt_at=now(), delivered_at=NULL`)
	if _, err := strict.Deliver(b.ctx); err != nil || !strings.Contains(b.val(`SELECT last_error FROM outbox`), "địa chỉ nội bộ") {
		t.Error("không được gửi vào mạng nội bộ", err)
	}
	b.sql(`UPDATE merchants SET webhook_secret='hỏng'`)
	b.sql(`UPDATE outbox SET next_attempt_at=now(), delivered_at=NULL`)
	if _, err := s.Deliver(b.ctx); err != nil || b.val(`SELECT last_error FROM outbox`) != "lỗi cấu hình khoá ký" {
		t.Error("không mở được khoá thì không được gửi tin thiếu chữ ký", err)
	}
	ds, err := s.List(b.ctx, b.id, 0, false, 0, 10)
	b.must(err)
	if ds[0].State() != "waiting" {
		t.Error(ds[0].State())
	}
	b.sql(`UPDATE outbox SET attempts=$1`, MaxAttempts)
	ds, _ = s.List(b.ctx, b.id, 0, true, 0, 10)
	if n, err := s.DeadCount(b.ctx, b.id); len(ds) != 1 || ds[0].State() != "dead" || n != 1 || err != nil {
		t.Error(ds, n, err)
	}
	b.sql(`UPDATE outbox SET delivered_at=now()`)
	if ds, _ = s.List(b.ctx, b.id, 0, false, 0, 10); ds[0].State() != "delivered" {
		t.Error(ds)
	}
}
