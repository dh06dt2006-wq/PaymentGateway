package momo

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	cardRef   = "card_ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	aesSecret = "0123456789abcdef0123456789abcdef"
)

var (
	momoKey = func() *rsa.PrivateKey { k, _ := rsa.GenerateKey(rand.Reader, 2048); return k }()
	der, _  = x509.MarshalPKIXPublicKey(&momoKey.PublicKey)
	pemKey  = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	setup   = gateway.CardSetup{Ref: cardRef, ReturnURL: "https://pay.shop.example/return/card/x", NotifyURL: "https://pay.shop.example/webhooks/u1"}
	linked  = gateway.Card{Customer: cardRef, Method: "TOKEN1"}
)

func walletCfg(change map[string]string) gateway.Config {
	m := map[string]string{"partner_code": "MOMO", "access_key": "AK", "secret_key": aesSecret, "endpoint": testURL, "public_key": pemKey}
	maps.Copy(m, change)
	return gateway.NewConfig(m)
}

// sealToken mã hoá như phía MoMo.
func sealToken(plain string) string {
	n := aes.BlockSize - len(plain)%aes.BlockSize
	b := append([]byte(plain), bytes.Repeat([]byte{byte(n)}, n)...)
	block, _ := aes.NewCipher([]byte(aesSecret))
	cipher.NewCBCEncrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(b, b)
	return base64.StdEncoding.EncodeToString(b)
}

// Chuỗi ký chép từ tài liệu, không dùng mã của adapter.
var signedAs = map[string]string{
	"create":               "accessKey=AK&amount=$amount&extraData=$extraData&ipnUrl=$ipnUrl&orderId=$orderId&orderInfo=$orderInfo&partnerClientId=$partnerClientId&partnerCode=$partnerCode&redirectUrl=$redirectUrl&requestId=$requestId&requestType=$requestType",
	"tokenization/cbQuery": "accessKey=AK&orderId=$orderId&partnerClientId=$partnerClientId&partnerCode=$partnerCode&requestId=$requestId",
	"tokenization/bind":    "accessKey=AK&callbackToken=$callbackToken&orderId=$orderId&partnerClientId=$partnerClientId&partnerCode=$partnerCode&requestId=$requestId",
	"tokenization/pay":     "accessKey=AK&amount=$amount&extraData=$extraData&orderId=$orderId&orderInfo=$orderInfo&partnerClientId=$partnerClientId&partnerCode=$partnerCode&requestId=$requestId&token=$token",
	"tokenization/delete":  "accessKey=AK&orderId=$orderId&partnerClientId=$partnerClientId&partnerCode=$partnerCode&requestId=$requestId&token=$token",
	"query":                "accessKey=AK&orderId=$orderId&partnerCode=$partnerCode&requestId=$requestId",
}

func fill(pattern string, m map[string]any) string {
	parts := strings.Split(pattern, "&")
	for i, p := range parts {
		k, v, _ := strings.Cut(p, "=")
		if strings.HasPrefix(v, "$") {
			parts[i] = fmt.Sprintf("%s=%v", k, m[k])
		}
	}
	return strings.Join(parts, "&")
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// sandbox trả lời theo từng lệnh và kiểm tra chữ ký. Lệnh không có câu trả lời là mất kết nối.
func sandbox(t *testing.T, answers map[string]string, sent *[]map[string]any) *Provider {
	return NewWith(false, transport(func(r *http.Request) (*http.Response, error) {
		op := strings.TrimPrefix(r.URL.String(), testURL+"/v2/gateway/api/")
		var in map[string]any
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if err := d.Decode(&in); err != nil {
			t.Error(err)
		}
		if in["signature"] != mac(aesSecret, fill(signedAs[op], in)) {
			t.Errorf("%s: sai chữ ký", op)
		}
		if s, ok := in["token"].(string); ok {
			b, _ := base64.StdEncoding.DecodeString(s)
			plain, err := rsa.DecryptPKCS1v15(nil, momoKey, b)
			if err != nil || string(plain) != `{"requireSecurityCode":false,"value":"TOKEN1"}` {
				t.Errorf("%s: token %s %v", op, plain, err)
			}
		}
		in["op"] = op
		*sent = append(*sent, in)
		body, ok := answers[op]
		if !ok {
			return nil, errors.New("mất kết nối")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}))
}

func code(err error) string {
	if r, ok := errors.AsType[*gateway.Rejection](err); ok {
		return r.Code
	}
	return ""
}

func TestPublicKey(t *testing.T) {
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	weak, _ := x509.MarshalPKIXPublicKey(&small.PublicKey)
	oneLine := strings.ReplaceAll(pemKey, "\n", " ") // dán vào ô một dòng
	for s, ok := range map[string]bool{pemKey: true, oneLine: true, base64.StdEncoding.EncodeToString(der): true, "": false, "???": false, "YWJj": false, base64.StdEncoding.EncodeToString(weak): false} {
		if err := checkPublicKey(s); (err == nil) != ok {
			t.Errorf("%.20q: %v", s, err)
		}
	}
}

func TestLinkWallet(t *testing.T) {
	var sent []map[string]any
	do := func(body string) (gateway.CardSession, error) {
		return sandbox(t, map[string]string{"create": body}, &sent).SetupCard(t.Context(), walletCfg(nil), setup)
	}
	s, err := do(`{"resultCode":0,"orderId":"` + cardRef + `","partnerClientId":"` + cardRef + `","payUrl":"https://test-payment.momo.vn/v2/gateway/pay?t=1"}`)
	if err != nil || s != (gateway.CardSession{ID: cardRef, URL: "https://test-payment.momo.vn/v2/gateway/pay?t=1"}) {
		t.Fatal(s, err)
	}
	if in := sent[0]; in["requestType"] != "linkWallet" || in["amount"] != json.Number("0") || in["ipnUrl"] != setup.NotifyURL || in["redirectUrl"] != setup.ReturnURL || in["partnerClientId"] != cardRef {
		t.Error("liên kết thì không được thu tiền", in)
	}
	if _, err := do(`{"resultCode":11,"message":"Access denied"}`); code(err) != "11" {
		t.Error(err)
	}
	for _, body := range []string{`x`, `{"resultCode":0}`, `{"resultCode":0,"payUrl":"https://evil.example/"}`, `{"resultCode":0,"payUrl":"http://x.momo.vn"}`, `{"resultCode":0,"orderId":"khac","payUrl":"https://x.momo.vn"}`,
		`{"resultCode":0,"partnerClientId":"khac","payUrl":"https://x.momo.vn"}`} {
		if s, err := do(body); err == nil || code(err) != "" {
			t.Error(body, s, err)
		}
	}
	n := len(sent)
	p := sandbox(t, nil, &sent)
	if _, err := p.SetupCard(t.Context(), walletCfg(map[string]string{"public_key": ""}), setup); err == nil || !strings.Contains(err.Error(), "Public Key") {
		t.Error("thiếu khoá thì liên kết cũng không trừ tiền được", err)
	}
	if _, err := New(true).SetupCard(t.Context(), walletCfg(nil), setup); err == nil || !strings.Contains(err.Error(), "APP_ENV") || len(sent) != n {
		t.Error(err)
	}
}

func TestWalletResult(t *testing.T) {
	var sent []map[string]any
	do := func(query, bind string) (gateway.CardResult, error) {
		a := map[string]string{"tokenization/cbQuery": query}
		if bind != "" {
			a["tokenization/bind"] = bind
		}
		return sandbox(t, a, &sent).CardResult(t.Context(), walletCfg(nil), cardRef)
	}
	const agreed = `{"resultCode":0,"orderId":"` + cardRef + `","callbackToken":"CB"}`
	token := func(plain string) string { return `{"resultCode":0,"aesToken":"` + sealToken(plain) + `"}` }
	r, err := do(agreed, token(`{"value":"TOKEN1","userAlias":"••••••3801","profileId":"0900000801"}`))
	if want := (gateway.CardResult{Ref: cardRef, Status: gateway.StatusPaid, Card: linked, Brand: "momo", Last4: "3801"}); err != nil || r != want {
		t.Fatal(r, err)
	}
	if sent[1]["callbackToken"] != "CB" || sent[0]["requestId"] == sent[1]["requestId"] {
		t.Error(sent)
	}
	if r, err := do(agreed, token(`{"value":"T"}`)); err != nil || r.Last4 != "" {
		t.Error(r, err)
	}
	for body, want := range map[string]gateway.Status{`{"resultCode":1000}`: gateway.StatusPending, `{"resultCode":1006}`: gateway.StatusFailed, `{"resultCode":1005}`: gateway.StatusFailed} {
		if r, err := do(body, ""); err != nil || r.Status != want || r.Card != (gateway.Card{}) {
			t.Error(body, r, err)
		}
	}
	for _, c := range [][2]string{{`x`, ``}, {`{"resultCode":42}`, ``}, {agreed, ``}, {agreed, `{"resultCode":13}`}, {agreed, `{"resultCode":0}`}, {agreed, `{"resultCode":0,"aesToken":"YWJj"}`},
		{agreed, `{"resultCode":0,"aesToken":"?"}`}, {agreed, token(`x`)}, {agreed, token(`{}`)}, {agreed, `{"resultCode":0,"aesToken":"` + base64.StdEncoding.EncodeToString(make([]byte, 16)) + `"}`}} {
		if r, err := do(c[0], c[1]); err == nil || r != (gateway.CardResult{}) {
			t.Error(c, r, err)
		}
	}
	if _, err := unseal("ngắn", sealToken(`{"value":"T"}`)); err == nil || strings.Contains(err.Error(), "ngắn") {
		t.Error("khoá sai độ dài", err)
	}
}

func TestChargeWallet(t *testing.T) {
	const paidQ = `{"partnerCode":"MOMO","orderId":"` + ref + `","resultCode":0,"amount":50000,"transId":99}`
	for name, c := range map[string]struct {
		pay, query    string
		want          gateway.Status
		raw, rejected string
	}{
		"trừ được":             {`{"resultCode":0,"amount":50000}`, paidQ, gateway.StatusPaid, "0", ""},
		"đang xử lý":           {`{"resultCode":7002}`, `{"partnerCode":"MOMO","orderId":"` + ref + `","resultCode":7002}`, gateway.StatusPending, "7002", ""},
		"bị từ chối":           {`{"resultCode":1003}`, `{"partnerCode":"MOMO","orderId":"` + ref + `","resultCode":1003}`, gateway.StatusFailed, "1003", ""},
		"không đủ tiền":        {`{"resultCode":1001}`, "", gateway.StatusFailed, "cannot_pay", ""},
		"đã gỡ":                {`{"resultCode":2001}`, "", gateway.StatusFailed, "unlinked", ""},
		"đòi OTP":              {`{"resultCode":8200}`, "", gateway.StatusFailed, "authentication_required", ""},
		"sai khoá":             {`{"resultCode":13}`, "", "", "", "13"},
		"trùng mã, chưa rõ":    {`{"resultCode":41}`, "", "", "", ""},
		"lỗi lạ, chưa rõ":      {`{"resultCode":99}`, "", "", "", ""},
		"mất câu trả lời":      {"", "", "", "", ""},
		"trừ rồi mà không tra": {`{"resultCode":0}`, "", "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var sent []map[string]any
			a := map[string]string{}
			if c.pay != "" {
				a["tokenization/pay"] = c.pay
			}
			if c.query != "" {
				a["query"] = c.query
			}
			r := req
			r.Amount = 50_000
			_, res, err := sandbox(t, a, &sent).ChargeCard(t.Context(), walletCfg(nil), r, linked)
			if code(err) != c.rejected || (err == nil) != (c.want != "") || res.Status != c.want || res.RawCode != c.raw {
				t.Error(res, err)
			}
			if c.want == gateway.StatusPaid && (res.Amount != 50_000 || res.Ref != ref || res.ProviderTxnID != "99") {
				t.Error(res)
			}
			if in := sent[0]; in["autoCapture"] != true || in["orderId"] != ref || in["partnerClientId"] != cardRef || in["amount"] != json.Number("50000") {
				t.Error(in)
			}
		})
	}
	// Chưa gửi được gì thì chắc chắn chưa trừ.
	if _, _, err := New(false).ChargeCard(t.Context(), walletCfg(map[string]string{"public_key": "x"}), req, linked); code(err) != "config" {
		t.Error(err)
	}
	if _, _, err := New(false).ChargeCard(t.Context(), walletCfg(nil), req, gateway.Card{Customer: cardRef, Method: strings.Repeat("x", 300)}); code(err) != "config" {
		t.Error("token dài hơn khoá mã hoá được", err)
	}
}

func TestUnlinkWallet(t *testing.T) {
	var sent []map[string]any
	for body, want := range map[string]string{`{"resultCode":0}`: "", `{"resultCode":2001}`: "", `{"resultCode":2012}`: "", `{"resultCode":3003}`: "3003"} {
		err := sandbox(t, map[string]string{"tokenization/delete": body}, &sent).RemoveCard(t.Context(), walletCfg(nil), linked)
		if code(err) != want || (err == nil) != (want == "") {
			t.Error(body, err)
		}
	}
	if err := sandbox(t, nil, &sent).RemoveCard(t.Context(), walletCfg(nil), linked); err == nil {
		t.Error("mất kết nối thì phải thử lại sau")
	}
	if err := New(false).RemoveCard(t.Context(), walletCfg(map[string]string{"public_key": ""}), linked); err == nil {
		t.Error("thiếu khoá")
	}
}

func TestWalletWebhook(t *testing.T) {
	const bound = "accessKey=AK&amount=$amount&callbackToken=$callbackToken&extraData=$extraData&message=$message&orderId=$orderId&orderInfo=$orderInfo&orderType=$orderType&partnerClientId=$partnerClientId&partnerCode=$partnerCode&payType=$payType&requestId=$requestId&responseTime=$responseTime&resultCode=$resultCode&transId=$transId"
	const gone = "accessKey=AK&orderId=$orderId&partnerClientId=$partnerClientId&partnerCode=$partnerCode&requestId=$requestId&requestType=$requestType&tokenType=$tokenType"
	send := func(pattern string, m map[string]any, key string) (gateway.Result, error) {
		m["signature"] = mac(key, fill(pattern, m))
		b, _ := json.Marshal(m)
		return New(false).ParseWebhook(walletCfg(nil), gateway.WebhookRequest{Body: b})
	}
	link := func(partner string) map[string]any {
		return map[string]any{"partnerCode": partner, "orderId": cardRef, "requestId": cardRef, "partnerClientId": cardRef, "amount": 0, "callbackToken": "CB", "extraData": "", "message": "ok",
			"orderInfo": "x", "orderType": "momo_wallet", "payType": "", "responseTime": 1, "resultCode": 0, "transId": 1}
	}
	if r, err := send(bound, link("MOMO"), aesSecret); err != nil || r != (gateway.Result{Ref: cardRef, CardSession: cardRef}) {
		t.Error("chỉ báo có thay đổi, không mang theo kết luận", r, err)
	}
	if _, err := send(bound, link("MOMO"), "khac"); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error(err)
	}
	if _, err := send(bound, link("KHAC"), aesSecret); err == nil {
		t.Error("tin của merchant khác")
	}
	off := func() map[string]any {
		return map[string]any{"partnerCode": "MOMO", "orderId": cardRef, "requestId": "r", "partnerClientId": cardRef, "requestType": "unbind", "tokenType": "wallet"}
	}
	if _, err := send(gone, off(), aesSecret); !errors.Is(err, gateway.ErrIgnored) {
		t.Error(err)
	}
	if _, err := send(gone, off(), "khac"); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error(err)
	}
}
