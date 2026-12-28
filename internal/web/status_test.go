package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
)

func TestStatusPage(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	var calls int
	var fail error
	st := ops.Status{OK: true, Notice: "Bảo trì <b>lúc 2 giờ</b>", Parts: []ops.Part{{Name: "VNPAY", OK: true}}, History: []ops.Incident{{Kind: ops.KindProvider, Subject: "momo", Detail: "chi tiết nội bộ", StartedAt: time.Now()}}}
	s := &status{log: log, load: func(context.Context) (ops.Status, error) { calls++; return st, fail }}
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		s.page(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	code, body := get("/status")
	if code != 200 || !strings.Contains(body, "đang hoạt động bình thường") || !strings.Contains(body, "Không gọi được cổng MoMo") || strings.Contains(body, "chi tiết nội bộ") || strings.Contains(body, "<b>") {
		t.Error(code, body)
	}
	if _, body := get("/status.json"); !strings.Contains(body, `"ok":true`) || strings.Contains(body, "nội bộ") || calls != 1 {
		t.Error("mỗi lượt xem không được hỏi database", calls, body)
	}
	fail, s.at = errors.New("mất kết nối tới 10.0.0.5"), time.Time{}
	if code, body := get("/status"); code != 503 || !strings.Contains(body, "Đang gián đoạn") || strings.Contains(body, "10.0.0.5") {
		t.Error(code, body)
	}
	if code, body := get("/status.json"); code != 503 || !strings.Contains(body, `"ok":false`) || calls != 2 {
		t.Error(code, calls, body)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	var fail error
	o := Options{MetricsToken: "0123456789abcdef", Admin: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/hong" {
			w.WriteHeader(500)
		}
	}), Metrics: func(_ context.Context, w io.Writer) error { io.WriteString(w, "tu_database 1\n"); return fail }}
	srv := httptest.NewServer(Handler(nil, log, o))
	defer srv.Close()
	get := func(path, token string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	get("/admin/x", "")
	get("/admin/hong", "")
	for _, token := range []string{"", "sai", "0123456789abcde"} {
		if code, body := get("/metrics", token); code != 401 || strings.Contains(body, "pgw_") {
			t.Error(token, code)
		}
	}
	code, body := get("/metrics", o.MetricsToken)
	for _, want := range []string{"pgw_database_up 1\n", `pgw_http_requests_total{area="admin",code="2xx"} 1`, `pgw_http_requests_total{area="admin",code="5xx"} 1`, `pgw_http_request_seconds_count{area="admin"} 2`, `le="+Inf"} 2`, "tu_database 1\n"} {
		if code != 200 || !strings.Contains(body, want) {
			t.Error(code, "thiếu", want, body)
		}
	}
	fail = errors.New("x")
	if code, body := get("/metrics", o.MetricsToken); code != 200 || !strings.Contains(body, "pgw_database_up 0\n") || strings.Contains(body, "tu_database") {
		t.Error("mất database vẫn phải trả được số liệu của tiến trình", code, body)
	}
	o.MetricsToken = ""
	off := httptest.NewServer(Handler(nil, log, o))
	defer off.Close()
	if res, err := http.Get(off.URL + "/metrics"); err != nil || res.StatusCode != 404 {
		t.Error("chưa đặt token thì không mở", err, res.StatusCode)
	}
}

// Tiền về lệch thì bên bán được báo ngay, đúng một lần, rồi nhận kết quả khi có người duyệt.
func TestReviewWebhook(t *testing.T) {
	m := bridge(t)
	id := m.order("p1", 20_000, "")["id"].(string)
	ref := m.attempt(id, "main")
	m.pay(ref, gateway.StatusPaid, 15_000)
	m.pay(ref, gateway.StatusPaid, 15_000)
	m.pay(ref, gateway.StatusPaid, 16_000)
	if v := m.wantEvents("payment.review"); v.Status != "review" || v.RequestID != "p1" {
		t.Error(v)
	}
}
