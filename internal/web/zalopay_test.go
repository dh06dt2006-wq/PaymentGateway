package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/zalopay"
)

var zaloConfig = map[string]string{"app_id": "7", "key1": "K1", "key2": "K2", "endpoint": "https://sb-openapi.zalopay.vn"}

type zaloFake struct {
	notify, query string
	wallet        map[string]string // lệnh agreement → câu trả lời
	pays          int
}

func (f *zaloFake) RoundTrip(r *http.Request) (*http.Response, error) {
	body := f.query
	if op, ok := strings.CutPrefix(r.URL.Path, "/v2/agreement/"); ok {
		body = f.wallet[op]
		if op == "pay" {
			f.pays++
		}
	}
	if strings.HasSuffix(r.URL.Path, "/create") {
		var in struct {
			CallbackURL string `json:"callback_url"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.notify = in.CallbackURL
		body = `{"return_code":1,"order_url":"https://qcgateway.zalopay.vn/x","zp_trans_token":"ZT"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestZaloPayFlow(t *testing.T) {
	t.Parallel()
	fake := &zaloFake{}
	m := providerShop(t, zalopay.NewWith(false, fake), "VND", zaloConfig)
	notify := func(ref string, amount int, secret string) int {
		t.Helper()
		data := fmt.Sprintf(`{"app_id":7,"app_trans_id":"%s_%s","amount":%d,"zp_trans_id":5}`, ref[:6], ref, amount)
		mac := hmac.New(sha256.New, []byte(secret))
		io.WriteString(mac, data)
		b, _ := json.Marshal(map[string]any{"data": data, "mac": hex.EncodeToString(mac.Sum(nil)), "type": 1})
		res, err := http.Post(fake.notify, "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			ReturnCode int `json:"return_code"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != 200 {
			t.Error(res.Status, err)
		}
		return out.ReturnCode
	}
	r1, r2, r3, r4 := m.buy("r1", 100_000), m.buy("r2", 50_000), m.buy("r3", 7000), m.buy("r4", 8000)
	for i, c := range []struct {
		ref    string
		amount int
		secret string
		want   int
	}{{r1, 100_000, "K1", 2}, {r1, 100_000, "K2", 1}, {r1, 100_000, "K2", 1}, {"261225999999999", 1, "K2", 2}, {r2, 10_000, "K2", 1}} {
		if got := notify(c.ref, c.amount, c.secret); got != c.want {
			t.Errorf("bước %d: return_code %d, muốn %d", i, got, c.want)
		}
	}
	m.expect(r1, "paid", 100_000)
	m.expect(r2, "review", 100_000)
	// Mất callback: khách quay về thì hỏi lại ZaloPay. Lỗi chữ ký không được coi là giao dịch thất bại.
	for _, c := range []struct {
		ref, answer, status string
		balance             int64
	}{{r3, `{"return_code":1,"sub_return_code":1,"amount":7000,"zp_trans_id":6}`, "paid", 107_000}, {r4, `{"return_code":2,"sub_return_code":-402}`, "pending", 107_000}} {
		fake.query = c.answer
		res, err := http.Get(m.url + "/return/" + c.ref)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		m.expect(c.ref, c.status, c.balance)
	}
}

// Liên kết ví, trừ tiền theo lịch, rồi khách tự gỡ liên kết trong ví.
func TestZaloPayWallet(t *testing.T) {
	t.Parallel()
	fake := &zaloFake{wallet: map[string]string{"bind": `{"return_code":1,"binding_qr_link":"https://sbbinding.zalopay.vn?binding_token=b"}`, "query": `{"return_code":2,"sub_return_code":-101}`,
		"unbind": `{"return_code":1}`}}
	m := providerShop(t, zalopay.NewWith(false, fake), "VND", zaloConfig)
	code, k := m.call("POST", "/api/v1/cards", `{"account_ref":"user-42","channel":"main"}`)
	if code != 201 || k["setup_url"] != "https://sbbinding.zalopay.vn?binding_token=b" {
		t.Fatal(code, k)
	}
	card := k["id"].(string)
	var session string
	m.scan(&session, `SELECT session_id FROM cards`)
	bound := fmt.Sprintf(`{"app_id":7,"app_trans_id":%q,"binding_id":"B1","pay_token":"T1","status":1,"masked_user_phone":"****3801"}`, session)
	notify := func() {
		t.Helper()
		mac := hmac.New(sha256.New, []byte("K2"))
		io.WriteString(mac, bound)
		b, _ := json.Marshal(map[string]any{"data": bound, "mac": hex.EncodeToString(mac.Sum(nil)), "type": 2})
		res, err := http.Post(m.svc.WebhookURL(m.channel), "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	status := func() any { _, k := m.call("GET", "/api/v1/cards/"+card, ""); return k["status"] }
	if notify(); status() != "pending" {
		t.Error("callback nói đã liên kết nhưng ZaloPay chưa xác nhận")
	}
	fake.wallet["query"] = `{"return_code":1,"data":` + bound + `}`
	notify()
	notify()
	if _, k := m.call("GET", "/api/v1/cards/"+card, ""); k["status"] != "active" || k["last4"] != "3801" || k["exp_year"] != nil {
		t.Fatal(k)
	}

	fake.wallet["pay"], fake.query = `{"return_code":1}`, `{"return_code":1,"amount":50000,"zp_trans_id":5}`
	a := m.autopay("d", "user-42", card, `"every":"day","amount":50000`)
	m.now(a)
	m.tick()
	if got := m.collected("user-42"); got != 50_000 || fake.pays != 1 {
		t.Fatal(got, fake.pays)
	}
	fake.wallet["pay"] = `{"return_code":2,"sub_return_code":-1002}`
	m.now(a)
	m.tick()
	if _, out := m.call("GET", "/api/v1/autopays/"+a, ""); out["status"] != "paused" || out["paused_reason"] != "unlinked" || fake.pays != 2 {
		t.Error("liên kết đã bị gỡ thì phải dừng ngay", out, fake.pays)
	}
	if code, _ := m.call("DELETE", "/api/v1/cards/"+card, ""); code != 200 && code != 204 {
		t.Error(code)
	}
	var left int
	if m.scan(&left, `SELECT count(*) FROM cards WHERE method_id <> ''`); left != 0 {
		t.Error("chưa gỡ liên kết ở ZaloPay")
	}
}
