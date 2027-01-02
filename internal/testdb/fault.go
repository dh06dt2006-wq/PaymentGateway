package testdb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Làm hỏng database có chủ đích: truy vấn thứ n chạy với ctx này trả lỗi như khi mất kết nối.

type faultKey struct{}

type fault struct {
	left  atomic.Int64
	fired atomic.Bool
}

func withFault(ctx context.Context, n int) (context.Context, *fault) {
	f := new(fault)
	f.left.Store(int64(n))
	return context.WithValue(ctx, faultKey{}, f), f
}

type tracer struct{}

func (tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(d.SQL, "SELECT set_config(") { // có hay không tuỳ kết nối lấy từ pool, đếm vào thì nhảy cóc truy vấn khác
		return ctx
	}
	if f, ok := ctx.Value(faultKey{}).(*fault); ok && f.left.Add(-1) == 0 {
		f.fired.Store(true)
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	return ctx
}

func (tracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Sweep chạy lại do cho tới khi nó xong mà không gặp lỗi nào, mỗi lần làm hỏng một truy vấn xa hơn. Nhờ vậy mọi chỗ dừng
// giữa chừng đều được thử, và việc làm lại sau đó phải chạy được. Trả số lần đã làm hỏng.
func Sweep(ctx context.Context, do func(ctx context.Context) error) (int, error) {
	for n := 1; ; n++ {
		ctx, f := withFault(ctx, n)
		if err := do(ctx); !f.fired.Load() {
			return n - 1, err
		}
	}
}

// Retry là Sweep mà do phải có chạm tới database và lần cuối phải thành công.
func Retry(t testing.TB, ctx context.Context, do func(ctx context.Context) error) {
	t.Helper()
	n, err := Sweep(ctx, do)
	if err != nil {
		t.Fatalf("hỏng %d lần rồi vẫn không làm lại được: %v", n, err)
	}
	if n == 0 {
		t.Fatal("không có truy vấn nào")
	}
}

// Faulty bọc máy chủ trong bài thử: mỗi yêu cầu được chạy với truy vấn thứ 1, 2, 3… bị hỏng cho tới khi xong trọn vẹn, và bài
// thử chỉ thấy câu trả lời cuối. Lỗi database phải ra mã 5xx: trả 4xx thì bên gọi tưởng chính mình sai và không thử lại.
func Faulty(t testing.TB, db *pgxpool.Pool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		failures := loginFailures(r.Context(), db)
		blamed := 0
		for n := 1; ; n++ {
			ctx, f := withFault(r.Context(), n)
			req := r.Clone(ctx)
			req.Body = io.NopCloser(bytes.NewReader(body))
			rec := httptest.NewRecorder()
			aborted := serve(h, rec, req)
			if f.fired.Load() && (aborted || rec.Code >= 400 || r.Method == http.MethodGet) {
				if rec.Code >= 400 && rec.Code < 500 {
					blamed = rec.Code
				}
				restoreLoginFailures(r.Context(), db, failures)
				continue
			}
			if blamed != 0 && rec.Code < 400 {
				t.Errorf("%s %s: lỗi database mà trả %d", r.Method, r.URL.Path, blamed)
			}
			if aborted {
				panic(http.ErrAbortHandler)
			}
			maps.Copy(w.Header(), rec.Header())
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			return
		}
	})
}

func serve(h http.Handler, w http.ResponseWriter, r *http.Request) (aborted bool) {
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			aborted = true
		}
	}()
	h.ServeHTTP(w, r)
	return false
}

// Lần đăng nhập hỏng vì database cũng bị đếm là một lần sai, nên trả lại số đếm như trước khi thử.
func loginFailures(ctx context.Context, db *pgxpool.Pool) (rows string) {
	db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(f),'[]')::text FROM login_failures f`).Scan(&rows)
	return rows
}

func restoreLoginFailures(ctx context.Context, db *pgxpool.Pool, rows string) {
	pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		tx.Exec(ctx, `DELETE FROM login_failures`)
		_, err := tx.Exec(ctx, `INSERT INTO login_failures SELECT * FROM jsonb_populate_recordset(NULL::login_failures, $1::jsonb)`, rows)
		return err
	})
}
