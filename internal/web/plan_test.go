package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// trial biến merchant thành cửa hàng tự đăng ký, chưa duyệt.
func (m *merchant) trial() {
	m.Helper()
	m.exec(`UPDATE merchants SET approved_at=NULL, website='https://hoa.example', plan_id=(SELECT id FROM plans WHERE code='free') WHERE id=$1`, m.id)
}

func (m *merchant) limit(set string) {
	m.Helper()
	m.exec(`UPDATE plans SET ` + set + ` WHERE code='trial'`)
}

func TestPlanLimits(t *testing.T) {
	m := bridge(t)
	try := func(req string, amount int64) string {
		t.Helper()
		code, out := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":%q,"amount":%d,"currency":"VND"}`, req, amount))
		if code == 201 || code == 200 {
			return ""
		}
		e := out["error"].(map[string]any)
		if code != 403 || e["code"] != "plan_limit_exceeded" {
			t.Fatal(code, out)
		}
		return e["message"].(string)
	}
	want := func(got, sub string) {
		t.Helper()
		if (sub == "") != (got == "") || !strings.Contains(got, sub) {
			t.Errorf("%q, muốn %q", got, sub)
		}
	}
	want(try("truoc", 1_000_000), "") // merchant do người vận hành tạo không có hạn mức
	m.exec(`UPDATE payments SET created_at=created_at-interval '40 days'`)
	m.trial()
	m.limit(`max_amount='{"VND":500000}', daily_amount='{"VND":900000}', monthly_payments=3`)
	want(try("a", 500_001), "tối đa 500.000")
	want(try("a", 500_000), "")
	want(try("a", 500_000), "") // gửi lại cùng request_id không tính thêm
	want(try("b", 400_001), "mỗi ngày")
	want(try("b", 400_000), "")
	m.exec(`UPDATE payments SET status='expired' WHERE request_id='b'`) // khách bỏ thì trả lại hạn mức
	want(try("c", 400_000), "")
	m.exec(`UPDATE payments SET created_at=date_trunc('month', now() AT TIME ZONE 'Asia/Ho_Chi_Minh') AT TIME ZONE 'Asia/Ho_Chi_Minh' WHERE request_id IN ('a','c')`)
	m.limit(`daily_amount='{}'`)
	want(try("d", 1000), "")
	want(try("e", 1000), "3 khoản mỗi tháng")
	m.limit(`monthly_payments=0, max_amount='{"USD":5}'`)
	want(try("e", 1000), "chưa nhận VND")
	m.limit(`max_amount='{}'`)
	want(try("e", 1000), "")

	// Gói đã trả tiền: còn hạn, trong thời gian chờ, rồi về gói miễn phí.
	m.exec(`INSERT INTO plans (code, name, max_amount) VALUES ('lon','Lớn','{"VND":800000}')`)
	m.exec(`UPDATE plans SET max_amount='{"VND":2000}' WHERE code='free'`)
	m.exec(`UPDATE merchants SET approved_at=now(), plan_id=(SELECT id FROM plans WHERE code='lon'), plan_until=now()+interval '1 day'`)
	want(try("g1", 800_000), "")
	m.exec(`UPDATE merchants SET plan_until=now()-interval '6 days'`)
	want(try("g2", 800_000), "")
	m.exec(`UPDATE merchants SET plan_until=now()-interval '8 days'`)
	want(try("g3", 800_000), "gói Miễn phí")
}

// Gọi cùng lúc cũng không vượt hạn mức.
func TestPlanLimitRace(t *testing.T) {
	m := bridge(t)
	m.trial()
	m.limit(`daily_amount='{"VND":5000}'`)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if code, _ := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"r%d","amount":1000,"currency":"VND"}`, i)); code == 201 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 5 {
		t.Error("phải đúng 5 khoản", ok.Load())
	}
}

func TestLinkOverPlan(t *testing.T) {
	m := bridge(t)
	m.trial()
	m.limit(`daily_amount='{"VND":1000}'`)
	l, err := m.svc.CreateLink(store.System(context.Background()), audit.CLI, m.id, payment.NewLink{Title: "x", Amount: 5000, Currency: "VND"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.PostForm(m.url+"/l/"+l.UID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != 400 || !strings.Contains(string(b), "chưa nhận thêm được khoản này") {
		t.Error(res.StatusCode, string(b))
	}
}

// Cửa hàng chưa duyệt: khách được nhắc và báo được lừa đảo; đủ ba người khác nhau báo thì tự khoá.
func TestAbuseReports(t *testing.T) {
	m := bridge(t)
	ctx := store.System(context.Background())
	m.exec(`INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ('vanhanh@example.com','x',true)`)
	id := func(req string) string { return m.order(req, 5000, "")["id"].(string) }
	report := func(id, query string) (int, string) {
		t.Helper()
		res, err := noFollow.PostForm(m.url+"/pay/"+id+"/report"+query, url.Values{"note": {"Tôi <b>không</b> mua gì\x00"}})
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode, res.Header.Get("Location")
	}
	first := id("p1")
	if _, body, _ := m.page("/pay/" + first); strings.Contains(body, "chưa được xác minh") {
		t.Error("cửa hàng đã duyệt thì không nhắc")
	}
	if code, _ := report(first, ""); code != 404 {
		t.Error("cửa hàng đã duyệt thì không nhận lời báo", code)
	}
	m.trial()
	if _, body, _ := m.page("/pay/" + first); !strings.Contains(body, "chưa được xác minh") || !strings.Contains(body, "<strong>hoa.example</strong>") {
		t.Error(body)
	}
	if code, to := report(first, "?embed=popup"); code != 303 || to != "/pay/"+first+"?embed=popup&reported=1" {
		t.Error(code, to)
	}
	if _, body, _ := m.page("/pay/" + first + "?reported=1"); !strings.Contains(body, "Đã nhận lời báo") {
		t.Error(body)
	}
	report(first, "") // báo lại cùng khoản không tính
	if code, _ := report("pay_khong_co", ""); code != 404 {
		t.Error(code)
	}
	var n int
	m.scan(&n, `SELECT count(*) FROM mails WHERE recipient='vanhanh@example.com' AND subject LIKE 'Cửa hàng bị báo lừa đảo%'`)
	if n != 1 {
		t.Error("người vận hành phải được báo", n)
	}
	ids := []string{id("q0"), id("q1"), id("q2"), id("q3")}
	for i, ip := range []string{"198.51.100.1", "198.51.100.1", "2001:db8::1", "2001:db8::2"} { // hai địa chỉ cùng dải /64 là một người
		if err := m.svc.ReportAbuse(ctx, ids[i], ip, strings.Repeat("a", 900)); err != nil {
			t.Fatal(err)
		}
	}
	var enabled bool
	if m.scan(&enabled, `SELECT enabled FROM merchants WHERE id=$1`, m.id); enabled {
		t.Error("ba người khác nhau báo thì phải khoá")
	}
	if code, _, _ := m.page("/pay/" + first); code != 404 {
		t.Error("khoá rồi thì trang thanh toán đóng", code)
	}
	m.scan(&n, `SELECT count(*) FROM audit_logs WHERE action='merchant.hold' AND merchant_id=$1`, m.id)
	if n != 1 {
		t.Error("chỉ khoá một lần", n)
	}
	rs, err := m.svc.AbuseReports(ctx, m.id)
	if err != nil || len(rs) != 5 || rs[4].Note != "Tôi <b>không</b> mua gì" || len(rs[0].Note) != 500 {
		t.Error(rs, err)
	}
	m.exec(`UPDATE abuse_reports SET created_at=now()-interval '200 days'`)
	if err := m.svc.Clean(ctx); err != nil {
		t.Fatal(err)
	}
	if rs, _ := m.svc.AbuseReports(ctx, m.id); len(rs) != 0 {
		t.Error("lời báo cũ phải được dọn")
	}
	m.exec(`ALTER TABLE abuse_reports RENAME TO x`)
	if code, _ := report(first, ""); code != 500 {
		t.Error(code)
	}
	s := &server{svc: m.svc, log: slog.New(slog.DiscardHandler), links: newLimiter(0, 0)}
	w, r := httptest.NewRecorder(), httptest.NewRequest("POST", "/pay/x/report", nil)
	r.RemoteAddr = "203.0.113.9:1"
	s.report(w, r)
	if w.Code != 429 {
		t.Error(w.Code)
	}
}
