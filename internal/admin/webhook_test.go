package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

type event struct {
	ID   string `json:"event_id"`
	Type string `json:"type"`
	Data struct {
		Ref        string `json:"transaction_ref"`
		Status     string `json:"status"`
		PaidAmount *int64 `json:"paid_amount"`
	} `json:"data"`
}

// receiver giả lập hệ thống của merchant, kiểm tra chữ ký như tài liệu hướng dẫn.
type receiver struct {
	*httptest.Server
	mu      sync.Mutex
	key     string
	status  int
	got     []event
	badSig  int
	reviews int
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{status: 200}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		body, _ := io.ReadAll(q.Body)
		sig := q.Header.Get("X-Signature")
		ts, _ := strconv.ParseInt(strings.TrimPrefix(strings.Split(sig, ",")[0], "t="), 10, 64)
		var e event
		json.Unmarshal(body, &e)
		// Bên nhận chỉ biết một khoá: chấp nhận nếu có một phần v1 khớp.
		_, want, _ := strings.Cut(notify.Sign(time.Unix(ts, 0), string(body), r.key), ",")
		if !slices.Contains(strings.Split(sig, ","), want) || time.Since(time.Unix(ts, 0)) > time.Minute || e.ID != q.Header.Get("X-Event-Id") {
			r.badSig++
		}
		if e.Type == "payment.review" { // chưa phải kết quả, đếm riêng
			r.reviews++
		} else {
			r.got = append(r.got, e)
		}
		w.WriteHeader(r.status)
	}))
	t.Cleanup(r.Close)
	return r
}

func (e *env) deliver() {
	e.Helper()
	var wg sync.WaitGroup // hai bản cùng gửi: không được gửi trùng
	for range 2 {
		wg.Go(func() {
			if _, err := e.hook.Deliver(context.Background()); err != nil {
				e.Error(err)
			}
		})
	}
	wg.Wait()
}

func (e *env) due() {
	e.Helper()
	_, err := e.db.Exec(e.ctx, `UPDATE outbox SET next_attempt_at=now()`)
	e.must(err)
}

func TestWebhookDelivery(t *testing.T) {
	e := setup(t)
	rcv := newReceiver(t)
	admin := e.login(account.Admin)
	before := e.buy("a", "r0", 1000)
	e.pay("a", before, 1000, "VND") // trước khi đặt URL: không báo

	_, body := admin.post("/admin/m/a/webhook/url", "url", rcv.URL+"/hook")
	rcv.key = regexp.MustCompile(`whsec_\w+`).FindString(body)
	if rcv.key == "" {
		t.Fatal(body)
	}
	if _, body := admin.get("/admin/m/a/webhook"); strings.Contains(body, rcv.key) {
		t.Error("khoá ký bị hiện lại")
	}

	paid := e.buy("a", "r1", 1000)
	e.pay("a", paid, 1000, "VND")
	e.pay("a", paid, 1000, "VND") // webhook lặp từ cổng: chỉ báo một lần
	short := e.buy("a", "r2", 1000)
	e.pay("a", short, 400, "VND") // vào "cần kiểm tra": chưa báo đã trả
	e.pay("b", e.buy("b", "r1", 1000), 1000, "VND")
	e.deliver()
	if len(rcv.got) != 1 || rcv.reviews != 1 || rcv.got[0].Type != "payment.paid" || rcv.got[0].Data.Ref != paid || rcv.got[0].Data.Status != "paid" ||
		*rcv.got[0].Data.PaidAmount != 1000 {
		t.Fatalf("%+v", rcv.got)
	}

	// Duyệt lệch tiền thì báo; phía nhận lỗi thì gửi lại cùng event_id tới khi hết lượt.
	rcv.status = 500
	admin.post("/admin/m/a/t/"+short+"/review", "action", "approve", "note", "ok")
	e.deliver()
	e.deliver() // chưa tới hẹn thì không gửi
	if len(rcv.got) != 2 || *rcv.got[1].Data.PaidAmount != 400 {
		t.Fatalf("%+v", rcv.got)
	}
	for range 12 {
		e.due()
		e.deliver()
	}
	if len(rcv.got) != 1+notify.MaxAttempts || rcv.got[len(rcv.got)-1].ID != rcv.got[1].ID {
		t.Fatal("số lần gửi", len(rcv.got))
	}
	if _, body := admin.get("/admin/m/a"); !strings.Contains(body, "1 webhook không gửi được") {
		t.Error("không cảnh báo tin chết")
	}
	_, body = admin.get("/admin/m/a/webhook?dead=1")
	if !strings.Contains(body, "HTTP 500") || strings.Contains(body, paid) {
		t.Error(body)
	}
	retry := regexp.MustCompile(`/webhook/\d+/retry`).FindString(body)
	rcv.status = 204
	if code, _ := admin.post("/admin/m/b" + retry); code != 404 {
		t.Error("gửi lại được tin qua merchant khác", code)
	}
	admin.post("/admin/m/a" + retry)
	e.deliver()
	if n, err := e.hook.DeadCount(e.ctx, e.ids["a"]); n != 0 || err != nil || len(rcv.got) != 2+notify.MaxAttempts {
		t.Error(n, err, len(rcv.got))
	}

	// Đổi khoá ký và khoá mã hoá chính.
	_, body = admin.post("/admin/m/a/webhook/secret")
	if !strings.Contains(body, "Ngừng khoá cũ ngay") {
		t.Error("phải báo đang trong thời gian chuyển khoá")
	}
	e.must(e.hook.Ping(e.ctx, audit.CLI, e.ids["a"])) // merchant chưa kịp cập nhật: khoá cũ vẫn kiểm tra được
	e.deliver()
	if rcv.badSig != 0 {
		t.Error("khoá cũ phải còn dùng được trong thời gian chuyển")
	}
	oldKey := rcv.key
	rcv.key = regexp.MustCompile(`whsec_\w+`).FindString(body)
	raw := func(b byte) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))) }
	both, err := secret.ParseKeyring("k2:" + raw('b') + ",k1:" + raw(0))
	e.must(err)
	if n, err := payment.New(e.db, nil, secret.LocalBox(both), "http://x", nil).RotateKeys(e.ctx, audit.CLI, both); err != nil || n == 0 {
		t.Fatal(n, err)
	}
	only, err := secret.ParseKeyring("k2:" + raw('b'))
	e.must(err)
	e.hook = notify.New(e.db, secret.LocalBox(only), true, slog.New(slog.DiscardHandler))
	e.must(e.hook.Ping(e.ctx, audit.CLI, e.ids["a"]))
	e.deliver()
	if last := rcv.got[len(rcv.got)-1]; last.Type != "ping" || rcv.badSig != 0 {
		t.Errorf("%+v, sai chữ ký %d", last, rcv.badSig)
	}
	admin.post("/admin/m/a/webhook/drop-secret")
	rcv.key = oldKey
	e.must(e.hook.Ping(e.ctx, audit.CLI, e.ids["a"]))
	e.deliver()
	if rcv.badSig != 1 {
		t.Error("khoá cũ phải ngừng ngay khi bấm nút", rcv.badSig)
	}
}

func TestWebhookBlocksPrivateNetwork(t *testing.T) {
	e := setup(t)
	rcv := newReceiver(t)
	strict := notify.New(e.db, secret.LocalBox(e.kr), false, slog.New(slog.DiscardHandler))
	for _, u := range []string{rcv.URL, "http://example.com", "https://user:pw@example.com", "ftp://x", "https://"} {
		if _, err := strict.SetURL(e.ctx, audit.CLI, e.ids["a"], u); err == nil {
			t.Error("chấp nhận", u)
		}
	}
	// URL https hợp lệ về hình thức nhưng trỏ vào máy nội bộ: chặn lúc kết nối.
	_, err := strict.SetURL(e.ctx, audit.CLI, e.ids["a"], strings.Replace(rcv.URL, "http://", "https://", 1))
	e.must(err)
	e.must(strict.Ping(e.ctx, audit.CLI, e.ids["a"]))
	if _, err := strict.Deliver(context.Background()); err != nil {
		t.Fatal(err)
	}
	ds, err := strict.List(e.ctx, e.ids["a"], 0, false, 0, 1)
	e.must(err)
	if ds[0].DeliveredAt != nil || !strings.Contains(ds[0].LastError, "nội bộ") || len(rcv.got) != 0 {
		t.Errorf("%+v", ds[0])
	}
}
