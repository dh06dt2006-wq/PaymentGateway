package momo

// Liên kết ví rồi trừ tiền khi khách vắng mặt, theo
// https://developers.momo.vn/v3/docs/payment/api/wallet/pay-with-token/. Merchant phải được MoMo duyệt tính năng này.
// Phần đã đối chiếu và phần còn suy đoán: docs/TECHNICAL_DESIGN.md mục 2.1.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.CardVault = (*Provider)(nil)

const cardPrefix = "card_" // mã thẻ trong app; mã giao dịch chỉ có chữ số

// publicKey nhận PEM hoặc base64 của DER, kể cả khi dán vào ô một dòng làm mất dấu xuống dòng.
func publicKey(s string) (*rsa.PublicKey, error) {
	s = strings.NewReplacer("-----BEGIN PUBLIC KEY-----", "", "-----END PUBLIC KEY-----", "").Replace(s)
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		return nil, errors.New("không phải khoá công khai dạng PEM hoặc base64")
	}
	k, _ := x509.ParsePKIXPublicKey(der)
	pub, ok := k.(*rsa.PublicKey)
	if !ok || pub.Size() < 256 {
		return nil, errors.New("phải là khoá công khai RSA từ 2048 bit, lấy trong trang MoMo dành cho doanh nghiệp")
	}
	return pub, nil
}

func checkPublicKey(s string) error {
	_, err := publicKey(s)
	return err
}

// seal mã hoá token bằng khoá công khai của MoMo, kiểu đệm PKCS#1 v1.5 như thư viện mà MoMo giới thiệu.
func seal(cfg gateway.Config, token string) (string, error) {
	pub, err := publicKey(cfg.Get("public_key"))
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]any{"value": token, "requireSecurityCode": false})
	out, err := rsa.EncryptPKCS1v15(rand.Reader, pub, b)
	return base64.StdEncoding.EncodeToString(out), err
}

type walletToken struct {
	Value string `json:"value"`
	Alias string `json:"userAlias"` // số ví đã che, chỉ còn 4 số cuối
}

// unseal giải mã aesToken: AES-CBC, khoá là Secret Key, IV toàn số 0.
func unseal(secret, s string) (t walletToken, err error) {
	bad := errors.New("không giải mã được token của MoMo")
	b, err := base64.StdEncoding.DecodeString(s)
	block, kerr := aes.NewCipher([]byte(secret))
	if err != nil || kerr != nil || len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return t, bad
	}
	cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(b, b)
	pad := int(b[len(b)-1])
	if pad == 0 || pad > aes.BlockSize || json.Unmarshal(b[:len(b)-pad], &t) != nil || t.Value == "" {
		return walletToken{}, bad
	}
	return t, nil
}

// signed gửi một lệnh có chữ ký tính trên đúng các trường keys.
func (p *Provider) signed(ctx context.Context, cfg gateway.Config, op string, m map[string]string, extra map[string]any, keys ...string) (map[string]string, error) {
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return nil, err
	}
	body := map[string]any{"partnerCode": cfg.Get("partner_code"), "lang": "vi"}
	m["partnerCode"] = cfg.Get("partner_code")
	for k, v := range m {
		body[k] = v
	}
	for k, v := range extra {
		body[k] = v
	}
	body["signature"] = mac(cfg.Get("secret_key"), "accessKey="+cfg.Get("access_key")+"&"+raw(m, keys...))
	res, _, err := p.call(ctx, cfg, op, body)
	if err != nil {
		return nil, err
	}
	if id := res["orderId"]; id != "" && id != m["orderId"] || res["partnerClientId"] != "" && res["partnerClientId"] != m["partnerClientId"] {
		return nil, errors.New("MoMo trả kết quả của yêu cầu khác")
	}
	return res, nil
}

// SetupCard mở trang để khách đồng ý liên kết ví. Số tiền 0 nghĩa là chỉ liên kết, không thu.
func (p *Provider) SetupCard(ctx context.Context, cfg gateway.Config, r gateway.CardSetup) (gateway.CardSession, error) {
	if err := checkPublicKey(cfg.Get("public_key")); err != nil { // thiếu thì liên kết xong cũng không trừ tiền được
		return gateway.CardSession{}, fmt.Errorf("kênh MoMo chưa có Public Key: %w", err)
	}
	m := map[string]string{"requestId": r.Ref, "orderId": r.Ref, "partnerClientId": r.Ref, "amount": "0", "orderInfo": "Lien ket vi",
		"redirectUrl": r.ReturnURL, "ipnUrl": r.NotifyURL, "requestType": "linkWallet", "extraData": ""}
	res, err := p.signed(ctx, cfg, "create", m, map[string]any{"amount": 0},
		"amount", "extraData", "ipnUrl", "orderId", "orderInfo", "partnerClientId", "partnerCode", "redirectUrl", "requestId", "requestType")
	if err != nil {
		return gateway.CardSession{}, err
	}
	if res["resultCode"] != "0" {
		return gateway.CardSession{}, rejection(res)
	}
	if !momoLink(res["payUrl"]) {
		return gateway.CardSession{}, errors.New("MoMo trả link liên kết ví không hợp lệ")
	}
	return gateway.CardSession{ID: r.Ref, URL: res["payUrl"]}, nil
}

// CardResult hỏi MoMo khách đã đồng ý chưa, rồi đổi mã tạm (sống 10 phút) lấy token.
func (p *Provider) CardResult(ctx context.Context, cfg gateway.Config, id string) (gateway.CardResult, error) {
	r := gateway.CardResult{Ref: id, Status: gateway.StatusPending}
	m := map[string]string{"requestId": rand.Text(), "orderId": id, "partnerClientId": id}
	res, err := p.signed(ctx, cfg, "tokenization/cbQuery", m, nil, "orderId", "partnerClientId", "partnerCode", "requestId")
	if err != nil {
		return gateway.CardResult{}, err
	}
	s, ok := outcome(res["resultCode"])
	if !ok {
		return gateway.CardResult{}, rejection(res)
	}
	if s != gateway.StatusPaid {
		r.Status = s
		return r, nil
	}
	m["requestId"], m["callbackToken"] = rand.Text(), res["callbackToken"]
	res, err = p.signed(ctx, cfg, "tokenization/bind", m, nil, "callbackToken", "orderId", "partnerClientId", "partnerCode", "requestId")
	if err != nil {
		return gateway.CardResult{}, err
	}
	if res["resultCode"] != "0" {
		return gateway.CardResult{}, rejection(res)
	}
	t, err := unseal(cfg.Get("secret_key"), res["aesToken"])
	if err != nil {
		return gateway.CardResult{}, err
	}
	r.Status, r.Brand, r.Last4 = gateway.StatusPaid, "momo", last4(t.Alias)
	r.Card = gateway.Card{Customer: id, Method: t.Value}
	return r, nil
}

func last4(s string) string {
	r := []rune(s)
	return string(r[max(0, len(r)-4):])
}

// declined: MoMo nói rõ là không trừ tiền, và vì sao.
var declined = map[string]string{"2001": "unlinked", "2012": "unlinked",
	"1001": "cannot_pay", "1002": "cannot_pay", "1004": "cannot_pay", "1007": "cannot_pay", "2007": "cannot_pay", "4001": "cannot_pay",
	// Hai mã sau chờ khách tự xác nhận bằng OTP hoặc link. Khách đang vắng mặt và app không gửi tiếp, nên không có tiền nào bị trừ.
	"8000": "authentication_required", "8200": "authentication_required"}

func (p *Provider) ChargeCard(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest, c gateway.Card) (string, gateway.Result, error) {
	token, err := seal(cfg, c.Method)
	if err != nil { // chưa gửi gì cho MoMo
		return "", gateway.Result{}, &gateway.Rejection{Code: "config", Message: err.Error()}
	}
	m := map[string]string{"requestId": r.Ref, "orderId": r.Ref, "partnerClientId": c.Customer, "amount": strconv.FormatInt(r.Amount, 10),
		"orderInfo": "Nap tien " + r.Ref, "extraData": "", "token": token}
	res, err := p.signed(ctx, cfg, "tokenization/pay", m, map[string]any{"amount": r.Amount, "autoCapture": true},
		"amount", "extraData", "orderId", "orderInfo", "partnerClientId", "partnerCode", "requestId", "token")
	if err != nil {
		return "", gateway.Result{}, err
	}
	code := res["resultCode"]
	if why := declined[code]; why != "" {
		return "", gateway.Result{Ref: r.Ref, Status: gateway.StatusFailed, Currency: "VND", RawCode: why}, nil
	}
	switch code {
	case "11", "12", "13", "20", "21", "22": // sai quyền, sai khoá, sai khuôn dạng hoặc số tiền: yêu cầu không được nhận
		return "", gateway.Result{}, rejection(res)
	}
	if _, ok := outcome(code); !ok {
		return "", gateway.Result{}, fmt.Errorf("MoMo chưa cho biết kết quả trừ tiền: %s", rejection(res))
	}
	// Câu trả lời không có chữ ký để đối chiếu, nên chốt bằng lệnh tra giao dịch như mọi khoản khác.
	out, err := p.Query(ctx, cfg, gateway.QueryRequest{Ref: r.Ref})
	return "", out, err
}

func (p *Provider) RemoveCard(ctx context.Context, cfg gateway.Config, c gateway.Card) error {
	token, err := seal(cfg, c.Method)
	if err != nil {
		return err
	}
	m := map[string]string{"requestId": rand.Text(), "orderId": rand.Text(), "partnerClientId": c.Customer, "token": token}
	res, err := p.signed(ctx, cfg, "tokenization/delete", m, nil, "orderId", "partnerClientId", "partnerCode", "requestId", "token")
	if err != nil {
		return err
	}
	switch res["resultCode"] {
	case "0", "2001", "2012": // hai mã sau: liên kết không còn
		return nil
	}
	return rejection(res)
}

// walletHook nhận tin về liên kết ví. Chữ ký gồm thêm callbackToken và partnerClientId. ok = false: không phải tin loại này.
func walletHook(m map[string]string, access, secret string) (r gateway.Result, ok bool, err error) {
	keys := []string{"amount", "callbackToken", "extraData", "message", "orderId", "orderInfo", "orderType", "partnerClientId", "partnerCode", "payType", "requestId", "responseTime", "resultCode", "transId"}
	switch {
	case m["requestType"] == "unbind": // khách tự gỡ trong ứng dụng MoMo; lần trừ kế tiếp sẽ nhận mã 2001 và dừng lịch
		keys, err = []string{"orderId", "partnerClientId", "partnerCode", "requestId", "requestType", "tokenType"}, gateway.ErrIgnored
	case !strings.HasPrefix(m["orderId"], cardPrefix):
		return r, false, nil
	}
	if !equal(mac(secret, "accessKey="+access+"&"+raw(m, keys...)), m["signature"]) {
		return r, true, gateway.ErrInvalidSignature
	}
	return gateway.Result{Ref: m["orderId"], CardSession: m["orderId"]}, true, err
}
