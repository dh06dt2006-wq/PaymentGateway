package admin

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

// split thay trang quản trị bằng một tiến trình không mở được khoá, như ROLE=admin. e.svc và e.rec thành tiến trình worker.
func (e *env) split() {
	e.Helper()
	pub, err := secret.ParsePublicKey(e.kr.PublicKey())
	e.must(err)
	box, log := secret.NewBox(pub, nil, "admin", true), slog.New(slog.DiscardHandler)
	svc := payment.New(e.db, gateway.NewRegistry(e.mock), box, "http://x", log)
	srv := httptest.NewServer(Handler(e.db, svc, account.New(e.db, e.kr), recon.New(e.ctx, e.db, svc, log), notify.New(e.db, box, true, log), System{}, false, log))
	e.Cleanup(srv.Close)
	e.url = srv.URL
}

// S8: trang quản trị nhập được key nhưng không mở được; việc cần gọi cổng do worker làm.
func TestAdminWithoutKeys(t *testing.T) {
	e := setup(t)
	ref := e.buy("a", "r1", 1000)
	e.split()
	b := e.login(account.Admin)

	if code, body := b.post("/admin/m/a/channels/new?provider=mock", "code", "k2", "name", "Kênh hai", "currency", "VND", "min", "1", "max", "1000", "cfg_secret", "bi-mat-moi"); code != 200 || strings.Contains(body, "bi-mat-moi") {
		t.Fatal(code, body)
	}
	if ch, err := e.svc.GetChannel(e.ctx, e.ids["a"], "k2"); err != nil {
		t.Fatal(err)
	} else if p, _, err := e.svc.CreatePayment(e.ctx, e.keys["a"], payment.PaymentRequest{RequestID: "k2", Channel: ch.Code, Flow: payment.FlowDirect, Amount: 1000, Currency: "VND"}); err != nil || p.Next == nil {
		t.Fatal("tiến trình gọi cổng phải mở được key nhập từ trang quản trị", err)
	}

	e.mock.SetStatus(ref, gateway.StatusPaid, 1000)
	code, body := b.post("/admin/m/a/t/" + ref + "/sync")
	if code != 200 || !strings.Contains(body, "Đã xếp hàng") {
		t.Fatal(code, body)
	}
	e.check("a", ref, "pending", 0)
	if n, err := e.svc.PollPending(context.Background(), payment.PollPolicy{MinAge: time.Hour, Interval: time.Hour, Batch: 10}); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	e.check("a", ref, "paid", 1000)
	if n, _ := e.svc.PollPending(context.Background(), payment.PollPolicy{MinAge: time.Hour, Interval: time.Hour, Batch: 10}); n != 0 {
		t.Error("yêu cầu đã làm xong không được lặp lại", n)
	}

	code, body = b.post("/admin/m/a/recon/api", "channel", "main", "from", today(), "to", today())
	if code != 200 || !strings.Contains(body, "Đang chờ tới lượt") {
		t.Fatal(code, body)
	}
	e.must(e.rec.Tick(context.Background(), time.Now(), -1))
	if r, kinds := e.finish("a"); r.Status != "done" || r.Matched != 1 || len(kinds) != 0 {
		t.Error(r, kinds)
	}

	code, body = b.post("/admin/m/a/keys", "name", "plugin", "scope", payment.ScopeCheckout, "days", "30")
	key := regexp.MustCompile(`pgs_\w+`).FindString(body)
	if code != 200 || key == "" {
		t.Fatal(code, body)
	}
	id := strings.Split(key, "_")[1]
	ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), "nonce-nonce-nonce"
	cr := payment.Credentials{KeyID: id, Timestamp: ts, Nonce: nonce, Method: "GET", URI: "/x", Signature: payment.SignRequest(key, ts, nonce, "GET", "/x", nil)}
	if _, err := e.svc.Authenticate(e.ctx, cr); err != nil {
		t.Error("key tạo ở trang quản trị phải dùng được ở API", err)
	}
}
