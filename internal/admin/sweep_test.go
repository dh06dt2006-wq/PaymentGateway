package admin

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const mark = "DAUVETCUAB" // có trong mọi thứ của merchant b

// seedB tạo cho merchant b mỗi thứ một cái và trả số hiệu của chúng, theo chữ đứng trước {tham số} trên đường dẫn.
func (e *env) seedB() map[string]string {
	e.Helper()
	id := e.ids["b"]
	ref := e.buy("b", "r1", 5000)
	e.pay("b", ref, 5000, "VND")
	p, _, err := e.svc.CreatePayment(e.ctx, e.keys["b"], payment.PaymentRequest{RequestID: "p1", Amount: 5000, Currency: "VND", Description: mark})
	e.must(err)
	paid, _, err := e.svc.CreatePayment(e.ctx, e.keys["b"], payment.PaymentRequest{RequestID: "p2", Amount: 5000, Currency: "VND", Channel: "main", Flow: "direct"})
	e.must(err)
	var paidRef string
	e.must(e.db.QueryRow(e.ctx, `SELECT ref FROM transactions WHERE payment_id=(SELECT id FROM payments WHERE uid=$1)`, paid.UID).Scan(&paidRef))
	e.pay("b", paidRef, 5000, "VND")
	e.mock.SetRefund(mock.RefundPending)
	refund, _, err := e.svc.CreateRefund(e.ctx, e.keys["b"], paid.UID, payment.GatewayRefundRequest{RequestID: "f1", Amount: 1000, Reason: mark})
	e.must(err)
	e.mock.SetRefund(mock.RefundOK)
	e.sql(`UPDATE refunds SET sent_at=now()-interval '1 day'`)
	l, err := e.svc.CreateLink(e.ctx, audit.CLI, id, payment.NewLink{Title: mark, Amount: 5000, Currency: "VND"})
	e.must(err)
	k, err := e.svc.SetupCard(e.ctx, e.keys["b"], payment.CardRequest{AccountRef: "u", Channel: "main"})
	e.must(err)
	e.mock.SaveCard(k.UID, mock.CardOK)
	_, _, err = e.svc.OnCardReturn(context.Background(), k.UID)
	e.must(err)
	auto, _, err := e.svc.CreateAutopay(e.ctx, audit.CLI, e.keys["b"], payment.AutopayRequest{RequestID: "a1", AccountRef: "u", CardID: k.UID, Type: "schedule", Every: "month", Amount: 5000})
	e.must(err)
	_, err = e.hook.SetURL(e.ctx, audit.CLI, id, "http://x.example/"+mark)
	e.must(err)
	e.must(e.hook.Ping(e.ctx, audit.CLI, id))
	_, err = e.acc.CreateUser(e.ctx, audit.CLI, "nguoi-cua-b@example.com", false)
	e.must(err)
	e.must(e.acc.SetMember(e.ctx, audit.CLI, id, "nguoi-cua-b@example.com", account.Admin))
	e.sql(`UPDATE transactions SET description='` + mark + `' WHERE merchant_id=2`)
	e.sql(`INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by) SELECT 2, id, 'api','manual','done', now(), now()+interval '1 day', '` + mark + `' FROM channels WHERE merchant_id=2`)
	e.sql(`INSERT INTO recon_items (merchant_id, run_id, kind, ref) SELECT 2, id, 'missing_local', '` + mark + `' FROM recon_runs WHERE merchant_id=2`)
	e.sql(`INSERT INTO connections (merchant_id, site, name, platform, webhook_url, webhook_secret, created_by) VALUES (2, 'https://` + mark + `', '` + mark + `', '', 'x', '', 'x')`)
	e.sql(`INSERT INTO api_keys (merchant_id, name, key_hash, scopes, connection_id) SELECT 2, '` + mark + `', 'x', '{payment:read}', id FROM connections`)
	num := func(sql string) string {
		var n int64
		e.must(e.db.QueryRow(e.ctx, sql).Scan(&n))
		return fmt.Sprint(n)
	}
	return map[string]string{"t": paidRef, "refunds": refund.ID, "payments": p.UID, "links": l.UID, "recon": num(`SELECT max(id) FROM recon_runs WHERE merchant_id=2`),
		"items": num(`SELECT max(id) FROM recon_items WHERE merchant_id=2`), "autopay": auto.UID, "cards": k.UID, "webhook": num(`SELECT max(id) FROM outbox WHERE merchant_id=2`),
		"connections": num(`SELECT max(id) FROM connections`), "channels": "main", "keys": num(`SELECT max(id) FROM api_keys WHERE merchant_id=2`), "members": num(`SELECT max(user_id) FROM merchant_users WHERE merchant_id=2`)}
}

var param = regexp.MustCompile(`([\w-]+)/\{(\w+)\}`)

// fill điền số hiệu thật vào đường dẫn của một trang.
func (e *env) fill(pattern, merchant string, ids map[string]string) string {
	e.Helper()
	path := param.ReplaceAllStringFunc(pattern, func(s string) string {
		m := param.FindStringSubmatch(s)
		switch {
		case m[2] == "m":
			return m[1] + "/" + merchant
		case m[1] == "support":
			return "support/revoke"
		case m[2] == "part":
			return m[1] + "/origins"
		case ids[m[1]] == "":
			e.Errorf("chưa có số hiệu thử cho %s ở %s", m[1], pattern)
		}
		return m[1] + "/" + ids[m[1]]
	})
	return strings.ReplaceAll(path, "{action}", map[bool]string{true: "cancel", false: "ack"}[strings.Contains(pattern, "autopay")])
}

// S9: người có quyền Quản trị ở merchant a mở MỌI trang, thử cả đường dẫn của merchant b lẫn số hiệu của b
// đặt vào đường dẫn của a.
func TestSweepPages(t *testing.T) {
	e := setup(t)
	id, ids := e.ids["b"], e.seedB()
	b := e.login(account.Admin)
	before := testdb.Snapshot(t, e.db, id)
	form := []string{"on", "1", "action", "approve", "note", "x", "amount", "1000", "role", "admin", "email", "axx@example.com", "enabled", "1", "name", "x", "min", "1", "max", "10", "cfg_secret", "x", "every", "month", "card", ids["cards"],
		"request_id", "z", "channel", "main", "from", today(), "to", today(), "title", "x", "currency", "VND", "origins", "", "url", ""}
	seen := 0
	for _, route := range (&ui{}).merchantRoutes() {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		for _, merchant := range []string{"b", "a"} {
			path := e.fill(pattern, merchant, ids)
			var code int
			var body string
			if method == "GET" {
				code, body = b.get(path)
			} else {
				code, body = b.post(path, form...)
			}
			if merchant == "b" && code != 404 {
				t.Errorf("%s: vào được trang của b: %d", route.pattern, code)
			}
			if code >= 500 {
				t.Errorf("%s: %d", route.pattern, code)
			}
			if strings.Contains(body, mark) || strings.Contains(body, "nguoi-cua-b") {
				t.Errorf("%s lộ dữ liệu của b", path)
			}
		}
		seen++
	}
	if seen < 45 {
		t.Error("quét được ít trang hơn dự kiến", seen)
	}
	if after := testdb.Snapshot(t, e.db, id); !maps.Equal(before, after) {
		t.Error("dữ liệu của b đã bị thay đổi", before, after)
	}
}
