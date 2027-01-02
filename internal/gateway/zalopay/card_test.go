package zalopay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	cardRef = "card_ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	bindID  = "261225_" + cardRef
)

var (
	wallet = gateway.Card{Customer: cardRef + "/BIND1", Method: "TOKEN1"}
	setup  = gateway.CardSetup{Ref: cardRef, ReturnURL: "https://pay.shop.example/return/card/x", NotifyURL: "https://pay.shop.example/webhooks/u1", CreatedAt: at}
)

// sandbox trả lời theo từng lệnh và kiểm tra chữ ký bằng chuỗi ký chép từ tài liệu, không dùng mã của adapter.
func sandbox(t *testing.T, answers map[string]string, sent *[]map[string]any) *Provider {
	signed := map[string][]string{"agreement/bind": {"app_id", "app_trans_id", "binding_data", "binding_type", "identifier", "max_amount", "req_date"},
		"agreement/query": {"app_id", "app_trans_id", "req_date"}, "agreement/pay": {"app_id", "identifier", "zp_trans_token", "pay_token", "req_date"},
		"agreement/unbind": {"app_id", "identifier", "binding_id", "req_date"}}
	return NewWith(false, fake(func(r *http.Request) (int, string) {
		op := strings.TrimPrefix(r.URL.String(), testURL+"/v2/")
		in := map[string]any{"op": op}
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if err := d.Decode(&in); err != nil {
			t.Error(err)
		}
		if f := signed[op]; f != nil {
			var parts []string
			for _, k := range f {
				if n, ok := in[k].(json.Number); ok {
					parts = append(parts, n.String())
				} else {
					parts = append(parts, in[k].(string))
				}
			}
			if in["mac"] != mac("KEY1", strings.Join(parts, "|")) {
				t.Errorf("%s: sai chữ ký", op)
			}
		}
		*sent = append(*sent, in)
		body, ok := answers[op]
		if !ok {
			return 502, ""
		}
		return 200, body
	}))
}

func code(err error) string {
	if r, ok := errors.AsType[*gateway.Rejection](err); ok {
		return r.Code
	}
	return ""
}

func TestBind(t *testing.T) {
	var sent []map[string]any
	do := func(body string) (gateway.CardSession, error) {
		return sandbox(t, map[string]string{"agreement/bind": body}, &sent).SetupCard(t.Context(), cfg, setup)
	}
	s, err := do(`{"return_code":1,"binding_token":"b","binding_qr_link":"https://sbbinding.zalopay.vn?binding_token=b"}`)
	if err != nil || s != (gateway.CardSession{ID: bindID, URL: "https://sbbinding.zalopay.vn?binding_token=b"}) || len(bindID) > 40 {
		t.Fatal(s, err)
	}
	if sent[0]["identifier"] != cardRef || sent[0]["callback_url"] != setup.NotifyURL || sent[0]["redirect_url"] != setup.ReturnURL {
		t.Error(sent[0])
	}
	if _, err := do(`{"return_code":2,"sub_return_code":-402,"sub_return_message":"Illegal"}`); code(err) != "-402" {
		t.Error(err)
	}
	for _, body := range []string{`x`, `{"return_code":1,"binding_qr_link":"https://evil.example"}`, `{"return_code":1,"binding_qr_link":"http://x.zalopay.vn"}`} {
		if s, err := do(body); err == nil || code(err) != "" {
			t.Error(body, s, err)
		}
	}
}

func TestBindingResult(t *testing.T) {
	var sent []map[string]any
	do := func(body string) (gateway.CardResult, error) {
		return sandbox(t, map[string]string{"agreement/query": body}, &sent).CardResult(t.Context(), cfg, bindID)
	}
	with := func(status, token string) string {
		return `{"return_code":1,"data":{"app_id":2553,"app_trans_id":"` + bindID + `","binding_id":"BIND1","pay_token":"` + token + `","status":` + status + `,"masked_user_phone":"****3801"}}`
	}
	if r, err := do(with("1", "TOKEN1")); err != nil || r != (gateway.CardResult{Ref: cardRef, Status: gateway.StatusPaid, Card: wallet, Brand: "zalopay", Last4: "3801"}) {
		t.Fatal(r, err)
	}
	for body, want := range map[string]gateway.Status{with("3", "T"): gateway.StatusFailed, with("4", "T"): gateway.StatusFailed, `{"return_code":3}`: gateway.StatusPending,
		`{"return_code":2,"sub_return_code":-101}`: gateway.StatusPending} {
		if r, err := do(body); err != nil || r.Status != want || r.Card != (gateway.Card{}) {
			t.Error(body, r, err)
		}
	}
	for _, body := range []string{"x", `{"return_code":2,"sub_return_code":-500}`, `{"return_code":1}`, with("1", ""), strings.Replace(with("1", "T"), bindID, "261225_card_X", 1)} {
		if r, err := do(body); err == nil {
			t.Error(body, r)
		}
	}
	if _, err := New(false).CardResult(t.Context(), cfg, tid); err == nil {
		t.Error("mã đơn thanh toán không phải mã liên kết")
	}
}

func TestCharge(t *testing.T) {
	const order, paidQ = `{"return_code":1,"zp_trans_token":"ZT","order_url":"https://x.zalopay.vn"}`, `{"return_code":1,"sub_return_code":1,"amount":50000,"zp_trans_id":9}`
	for name, c := range map[string]struct {
		create, pay, query string
		want               gateway.Status
		raw, rejected      string
	}{
		"trừ được":                      {order, `{"return_code":1}`, paidQ, gateway.StatusPaid, "1", ""},
		"đang xử lý":                    {order, `{"return_code":3}`, `{"return_code":3,"sub_return_code":5}`, gateway.StatusPending, "5", ""},
		"khách đã gỡ":                   {order, `{"return_code":2,"sub_return_code":-1002}`, "", gateway.StatusFailed, "unlinked", ""},
		"ví không đủ":                   {order, `{"return_code":2,"sub_return_code":-1010}`, "", gateway.StatusFailed, "cannot_pay", ""},
		"bảo trì":                       {order, `{"return_code":2,"sub_return_code":-1801}`, "", "", "", "-1801"},
		"tạo đơn bị từ chối":            {`{"return_code":2,"sub_return_code":-402}`, "", "", "", "", "order"},
		"không tạo được đơn":            {"", "", "", "", "", "order"},
		"không có mã trừ tiền":          {`{"return_code":1}`, "", "", "", "", "order"},
		"lệnh trừ mất phản hồi":         {order, "", "", "", "", ""},
		"lỗi hệ thống của ZaloPay":      {order, `{"return_code":2,"sub_return_code":-500}`, "", "", "", ""},
		"trừ xong nhưng không tra được": {order, `{"return_code":1}`, "", "", "", ""},
	} {
		var sent []map[string]any
		answers := map[string]string{}
		for op, body := range map[string]string{"create": c.create, "agreement/pay": c.pay, "query": c.query} {
			if body != "" {
				answers[op] = body
			}
		}
		id, r, err := sandbox(t, answers, &sent).ChargeCard(t.Context(), cfg, req, wallet)
		if c.want == "" {
			if err == nil || code(err) != c.rejected {
				t.Error(name, r, err)
			}
			continue
		}
		if err != nil || id != tid || r.Ref != ref || r.Status != c.want || r.RawCode != c.raw {
			t.Error(name, id, r, err)
		}
		if p := sent[1]; p["identifier"] != cardRef || p["pay_token"] != "TOKEN1" || p["zp_trans_token"] != "ZT" {
			t.Error(name, p)
		}
	}
	if _, _, err := New(false).ChargeCard(t.Context(), cfg, req, gateway.Card{Customer: "x", Method: "y"}); code(err) != "config" {
		t.Error(err)
	}
}

func TestUnbind(t *testing.T) {
	for body, ok := range map[string]bool{`{"return_code":1}`: true, `{"return_code":2,"sub_return_code":-101}`: true, `{"return_code":2,"sub_return_code":-500}`: false, "x": false} {
		var sent []map[string]any
		if err := sandbox(t, map[string]string{"agreement/unbind": body}, &sent).RemoveCard(t.Context(), cfg, wallet); (err == nil) != ok || sent[0]["binding_id"] != "BIND1" {
			t.Error(body, err, sent)
		}
	}
	if New(false).RemoveCard(t.Context(), cfg, gateway.Card{Customer: "x"}) == nil {
		t.Error("thiếu mã liên kết")
	}
}

// Callback mẫu lấy nguyên từ tài liệu, có chữ ký mẫu; mã đơn không phải do app này tạo.
const officialBinding = `{"data": "{\"app_id\":123007,\"app_trans_id\":\"260507_13340505426\",\"binding_id\":\"260507KzXdbBvR1rVxyHRWE242m7va8Y\",\"pay_token\":\"MJGYZTAWNMYTNME1ZS0ZNMUZLWI3MZUTZDJMYTK4ZJY2MMFM\",\"merchant_user_id\":\"Test Balance\",\"zp_user_id\":\"zuINqcgQ6zwn4lLYMLEzrUOdTAy-PyJL02lrw6MTmw0\",\"masked_user_phone\":\"****3801\",\"server_time\":1778135665,\"status\":1,\"msg_type\":1,\"expiry_timestamp_in_ms\":2093754865481}","mac": "6f193df9202d42d95e2ebfb1b98ca715a547e0f78b902f4c9868297ddac92df2","type": 2}`

func TestBindingHook(t *testing.T) {
	p := New(false)
	data := func(id, binding string) string {
		return `{"app_id":2553,"app_trans_id":"` + id + `","binding_id":"` + binding + `","status":1}`
	}
	if r, err := hook(p, cfg, data(bindID, "BIND1"), "KEY2", 2); err != nil || r != (gateway.Result{Ref: cardRef, CardSession: bindID}) {
		t.Error(r, err)
	}
	if _, err := hook(p, cfg, data("260507_13340505426", "B"), "KEY2", 2); !errors.Is(err, gateway.ErrIgnored) {
		t.Error("liên kết của hệ thống khác", err)
	}
	if _, err := hook(p, cfg, data(bindID, "B"), "KEY1", 2); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error(err)
	}
	for _, d := range []string{"x", data(bindID, ""), strings.Replace(data(bindID, "B"), "2553", "9", 1)} {
		if r, err := hook(p, cfg, d, "KEY2", 2); err == nil || errors.Is(err, gateway.ErrIgnored) {
			t.Error(d, r, err)
		}
	}
	// Đổi type không ký được để biến liên kết thành khoản thu, hay ngược lại.
	if r, err := hook(p, cfg, data(bindID, "B"), "KEY2", 1); err == nil {
		t.Error(r)
	}
	if _, err := p.ParseWebhook(cfg, gateway.WebhookRequest{Body: []byte(officialBinding)}); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("mẫu ký bằng khoá khác", err)
	}
}

func TestBadBody(t *testing.T) {
	if _, err := New(false).call(t.Context(), cfg, "x", map[string]any{"f": func() {}}); err == nil {
		t.Error("nội dung không thành JSON được")
	}
	if _, err := New(false).call(nil, cfg, "x", nil); err == nil { //nolint:staticcheck
		t.Error("thiếu context")
	}
}
