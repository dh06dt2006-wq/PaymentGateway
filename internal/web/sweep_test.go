package web

import (
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const mark = "DAUVETCUAA" // có trong mọi thứ của merchant a; không bao giờ được hiện cho merchant b

// seed tạo cho merchant a mỗi thứ một cái và trả các giá trị điền được vào {tham số} trên đường dẫn.
func (m *merchant) seed() map[string]string {
	m.Helper()
	m.rule(payment.CreditConfig{PerAmount: 1, Credits: 1})
	ref := m.topup("r1", 5000)
	m.pay(ref, gateway.StatusPaid, 5000)
	m.exec(`UPDATE transactions SET description=$1, account_ref='user-42'`, mark)
	if code, out := m.debit("d1", "user-42", 1000); code != 201 {
		m.Fatal(out)
	}
	pay := m.order("p1", 5000, `,"description":"`+mark+`","account_ref":"user-42"`)["id"].(string)
	m.pay(m.attempt(pay, "main"), gateway.StatusPaid, 5000)
	if code, out := m.refund(pay, "f1", 1000, `,"reason":"`+mark+`"`); code != 201 {
		m.Fatal(out)
	}
	card := m.saveCard("user-42", mock.CardOK)
	auto := m.autopay("a1", "user-42", card, `"type":"schedule","every":"month","amount":5000`)
	m.exec(`UPDATE credit_rules SET unit=$1`, mark)
	return map[string]string{"payments": pay, "topups": ref, "cards": card, "autopays": auto, "wallets": "user-42"}
}

// S9: gọi MỌI đường dẫn API bằng key đủ quyền của merchant khác, với số hiệu thật của merchant a.
func TestSweepAPI(t *testing.T) {
	e := setup(t)
	a, b := e.merchant("a"), e.merchant("b")
	ids := a.seed()
	bodies := map[string]string{ // thêm đường dẫn POST thì phải khai nội dung ở đây
		"/api/v1/payments":                  `{"request_id":"x","amount":5000,"currency":"VND","account_ref":"user-42","card_id":"` + ids["cards"] + `"}`,
		"/api/v1/payments/{id}/credit_ack":  `{}`,
		"/api/v1/payments/{id}/refunds":     `{"request_id":"x","amount":1000}`,
		"/api/v1/credit_quotes":             `{"amount":5000,"currency":"VND"}`,
		"/api/v1/topups":                    `{"request_id":"x","amount":5000,"account_ref":"user-42","card_id":"` + ids["cards"] + `"}`,
		"/api/v1/wallets/{account}/debits":  `{"request_id":"x","amount":1000,"currency":"VND"}`,
		"/api/v1/wallets/{account}/refunds": `{"request_id":"x","debit_request_id":"d1"}`,
		"/api/v1/cards":                     `{"account_ref":"user-42","channel":"khong-co"}`,
		"/api/v1/autopays":                  `{"request_id":"x","amount":5000,"account_ref":"user-42","card_id":"` + ids["cards"] + `","type":"schedule","every":"day"}`,
		"/api/v1/autopays/{id}/{action}":    ``,
	}
	before := testdb.Snapshot(t, e.db, a.id)
	param := regexp.MustCompile(`\{\w+\}`)
	query := map[string]string{"/api/v1/cards": "?account_ref=user-42", "/api/v1/autopays": "?account_ref=user-42"}
	seen := 0
	for _, route := range (&server{}).api() {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		body, ok := bodies[pattern]
		if method == "POST" && !ok {
			t.Errorf("chưa khai nội dung thử cho %s", route.pattern)
		}
		kind := strings.Split(pattern, "/")[3]
		path := strings.ReplaceAll(pattern, "{action}", "cancel")
		hasID := param.MatchString(path)
		if hasID && ids[kind] == "" {
			t.Errorf("chưa có số hiệu thử cho %s", route.pattern)
		}
		req, _ := http.NewRequest(method, e.url+param.ReplaceAllString(path, ids[kind])+map[bool]string{true: query[pattern]}[method == "GET"], strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+b.key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(res.Body)
		res.Body.Close()
		want := res.StatusCode >= 400 && res.StatusCode < 500
		if method == "GET" && (!hasID || kind == "wallets") { // danh sách của b, hoặc mã khách do b tự đặt: trống
			want = res.StatusCode == 200
		}
		if !want {
			t.Errorf("%s: %d %s", route.pattern, res.StatusCode, out)
		}
		if strings.Contains(string(out), mark) || strings.Contains(string(out), `"balance":4000`) {
			t.Errorf("%s lộ dữ liệu của a: %s", route.pattern, out)
		}
		seen++
	}
	if seen < 23 {
		t.Error("quét được ít đường dẫn hơn dự kiến", seen)
	}
	if after := testdb.Snapshot(t, e.db, a.id); !maps.Equal(before, after) {
		t.Error("dữ liệu của a đã bị thay đổi", before, after)
	}

	// Lớp thứ hai: quên hẳn điều kiện merchant_id trong câu SQL thì database vẫn chặn.
	for _, table := range append(testdb.MerchantTables(t, e.db), "merchants", "transaction_events", "webhook_events") {
		var secured bool
		e.scan(&secured, `SELECT relrowsecurity AND relforcerowsecurity FROM pg_class WHERE oid=$1::regclass`, table)
		if !secured {
			t.Errorf("bảng %s chưa bật ngăn cách theo merchant", table)
		}
		col := "merchant_id"
		switch table {
		case "merchants":
			col = "id"
		case "transaction_events", "webhook_events":
			col = "$1::bigint"
		}
		var n int
		if err := e.db.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: chưa đặt phạm vi mà vẫn đọc được %d dòng (%v)", table, n, err)
		}
		if col == "$1::bigint" {
			continue
		}
		if err := e.db.QueryRow(store.Merchant(t.Context(), b.id), `SELECT count(*) FROM `+table+` WHERE `+col+`=$1`, a.id).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: merchant b đọc được %d dòng của a (%v)", table, n, err)
		}
	}
	asB := store.Merchant(t.Context(), b.id)
	for _, sql := range []string{`UPDATE channels SET enabled=false`, `UPDATE merchants SET webhook_url='https://ke-gian.example'`, `DELETE FROM outbox`, `UPDATE payments SET return_url='https://ke-gian.example'`} {
		if _, err := e.db.Exec(asB, sql); err != nil {
			t.Fatal(sql, err)
		}
	}
	if _, err := e.db.Exec(asB, `INSERT INTO credit_rules (merchant_id, uid, currency, unit, config, active) VALUES ($1,'x','VND','x','{}',false)`, a.id); err == nil {
		t.Error("merchant b ghi được dòng mang tên a")
	}
	if after := testdb.Snapshot(t, e.db, a.id); !maps.Equal(before, after) {
		t.Error("câu lệnh thiếu điều kiện của b đã sửa dữ liệu của a")
	}
	var n int
	if err := pgx.BeginFunc(asB, e.db, func(tx pgx.Tx) error {
		return tx.QueryRow(asB, `SELECT count(DISTINCT merchant_id) FROM channels`).Scan(&n)
	}); err != nil || n != 1 {
		t.Error("trong transaction", n, err)
	}
}
