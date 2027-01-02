// Package zalopay nối cổng ZaloPay (OpenAPI v2).
//
// Giao thức theo https://docs.zalopay.vn/docs/specs/order-create, order-query,
// callback và trang status-codes.
package zalopay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	liveURL     = "https://openapi.zalopay.vn"
	testURL     = "https://sb-openapi.zalopay.vn"
	maxResponse = 1 << 20
	appUser     = "topup" // bắt buộc; không gửi mã tài khoản của khách sang cổng
)

type Provider struct {
	client     *http.Client
	production bool
}

// New: production cấm địa chỉ thử, vì tiền thử sẽ được cộng như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, client: &http.Client{
		Transport:     rt,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "zalopay", Name: "ZaloPay", Currencies: []string{"VND"},
		Fields: []gateway.Field{
			{Key: "app_id", Label: "App ID", Required: true, Check: checkAppID, Help: "ZaloPay cấp khi đăng ký, chỉ gồm chữ số."},
			{Key: "key1", Label: "Key 1", Secret: true, Required: true},
			{Key: "key2", Label: "Key 2", Secret: true, Required: true},
			{Key: "endpoint", Label: "Địa chỉ API", Required: true, Check: p.checkEndpoint,
				Help: "Môi trường thử: " + testURL + ". Môi trường thật: " + liveURL + "."},
		},
	}
}

func checkAppID(v string) error {
	if n, err := strconv.ParseInt(v, 10, 32); err != nil || n <= 0 || strconv.FormatInt(n, 10) != v {
		return errors.New("chỉ gồm chữ số")
	}
	return nil
}

func (p *Provider) checkEndpoint(v string) error {
	switch {
	case v == liveURL, v == testURL && !p.production:
		return nil
	case v == testURL:
		return errors.New("không dùng môi trường thử của ZaloPay khi APP_ENV=production")
	}
	return errors.New("chỉ nhận " + liveURL + " hoặc " + testURL)
}

func mac(key string, parts ...string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(m.Sum(nil))
}

// transID: ZaloPay đòi mã bắt đầu bằng ngày tạo yymmdd giờ Việt Nam; sáu số đầu của ref chính là ngày đó.
func transID(ref string) (string, error) {
	if len(ref) <= 6 {
		return "", fmt.Errorf("mã %q không dùng làm app_trans_id được", ref)
	}
	return ref[:6] + "_" + ref, nil
}

func refOf(transID string) (string, bool) {
	date, ref, ok := strings.Cut(transID, "_")
	return ref, ok && len(date) == 6 && len(ref) > 6 && strings.HasPrefix(ref, date)
}

type response struct {
	ReturnCode       int    `json:"return_code"`
	ReturnMessage    string `json:"return_message"`
	SubReturnCode    int    `json:"sub_return_code"`
	SubReturnMessage string `json:"sub_return_message"`
	OrderURL         string `json:"order_url"`
	QRCode           string `json:"qr_code"`
	Amount           int64  `json:"amount"`
	ZPTransID        int64  `json:"zp_trans_id"`
	RefundID         int64  `json:"refund_id"`

	ZPTransToken  string          `json:"zp_trans_token"`
	BindingQRLink string          `json:"binding_qr_link"`
	Data          json.RawMessage `json:"data"`
}

func (r response) rejection() error {
	msg := r.SubReturnMessage
	if msg == "" {
		msg = r.ReturnMessage
	}
	return &gateway.Rejection{Code: strconv.Itoa(r.SubReturnCode), Message: msg}
}

// order tạo đơn phía ZaloPay, cho cả khách tự trả lẫn trừ tiền từ ví đã liên kết.
func (p *Provider) order(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (id string, res response, err error) {
	if id, err = transID(r.Ref); err != nil {
		return "", res, err
	}
	embed, _ := json.Marshal(map[string]any{"redirecturl": r.ReturnURL, "preferred_payment_method": []string{}})
	const item = "[]"
	appTime := r.CreatedAt.UnixMilli()
	res, err = p.call(ctx, cfg, "create", map[string]any{
		"app_id": json.Number(cfg.Get("app_id")), "app_user": appUser, "app_trans_id": id, "app_time": appTime, "amount": r.Amount,
		"expire_duration_seconds": min(2592000, max(300, int64(r.ExpiresAt.Sub(r.CreatedAt).Seconds()))),
		"description":             "Nap tien " + r.Ref, "callback_url": r.NotifyURL, "item": item, "embed_data": string(embed), "bank_code": "",
		"mac": mac(cfg.Get("key1"), cfg.Get("app_id"), id, appUser, strconv.FormatInt(r.Amount, 10), strconv.FormatInt(appTime, 10), string(embed), item),
	})
	if err == nil && res.ReturnCode != 1 {
		err = res.rejection()
	}
	return id, res, err
}

func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	id, res, err := p.order(ctx, cfg, r)
	if err != nil {
		return gateway.Payment{}, err
	}
	u, err := url.Parse(res.OrderURL)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".zalopay.vn") {
		return gateway.Payment{}, errors.New("ZaloPay trả link thanh toán không hợp lệ")
	}
	return gateway.Payment{PayURL: res.OrderURL, QRData: res.QRCode, ProviderOrderID: id}, nil
}

type callback struct {
	AppID      json.Number `json:"app_id"`
	AppTransID string      `json:"app_trans_id"`
	Amount     int64       `json:"amount"`
	ZPTransID  int64       `json:"zp_trans_id"`
}

// ParseWebhook: ZaloPay chỉ gọi khi đã thu tiền, nên không có trường trạng thái.
func (p *Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	var e struct {
		Data, MAC string
		Type      int
	}
	if err := json.Unmarshal(r.Body, &e); err != nil {
		return gateway.Result{}, err
	}
	key := cfg.Get("key2")
	if key == "" || !hmac.Equal([]byte(mac(key, e.Data)), []byte(e.MAC)) {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.Result{}, err
	}
	if e.Type == 2 { // thông báo liên kết ví
		return bindingHook(cfg, e.Data)
	}
	if e.Type != 1 {
		return gateway.Result{}, gateway.ErrIgnored
	}
	var d callback
	if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
		return gateway.Result{}, err
	}
	// type không nằm trong phần được ký, nên data phải tự chứng tỏ là một khoản thanh toán.
	if d.AppID.String() != cfg.Get("app_id") || d.Amount <= 0 || d.ZPTransID <= 0 {
		return gateway.Result{}, errors.New("sai app_id hoặc thiếu thông tin thanh toán")
	}
	ref, ok := refOf(d.AppTransID)
	if !ok { // đơn hợp lệ nhưng do hệ thống khác dùng chung app_id tạo ra
		ref = d.AppTransID
	}
	return paid(ref, d.Amount, d.ZPTransID), nil
}

func paid(ref string, amount, txn int64) gateway.Result {
	return gateway.Result{Ref: ref, ProviderTxnID: strconv.FormatInt(txn, 10), Status: gateway.StatusPaid, Amount: amount, Currency: "VND", RawCode: "1"}
}

// WebhookReply: 1 là đã nhận, 0 là xin gọi lại, 2 là không hợp lệ. Lệch tiền cũng
// trả 1 vì đã ghi nhận để người duyệt.
func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code, msg := 1, "success"
	switch o {
	case gateway.OutcomeError:
		code, msg = 0, "temporary error"
	case gateway.OutcomeInvalidSignature:
		code, msg = 2, "mac not equal"
	case gateway.OutcomeNotFound:
		code, msg = 2, "order not found"
	case gateway.OutcomeBadRequest:
		code, msg = 2, "invalid data"
	}
	return gateway.Reply{Status: http.StatusOK, ContentType: "application/json", Body: fmt.Sprintf(`{"return_code":%d,"return_message":%q}`, code, msg)}
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	id, err := transID(q.Ref)
	if err != nil {
		return gateway.Result{}, err
	}
	key := cfg.Get("key1")
	res, err := p.call(ctx, cfg, "query", map[string]any{"app_id": json.Number(cfg.Get("app_id")), "app_trans_id": id, "mac": mac(key, cfg.Get("app_id"), id, key)})
	if err != nil {
		return gateway.Result{}, err
	}
	// Phản hồi không có chữ ký; tin cậy dựa vào TLS tới địa chỉ cố định của ZaloPay.
	r := gateway.Result{Ref: q.Ref, Currency: "VND", RawCode: strconv.Itoa(res.SubReturnCode)}
	switch res.ReturnCode {
	case 1:
		if res.Amount <= 0 || res.ZPTransID <= 0 {
			return gateway.Result{}, errors.New("ZaloPay báo thành công nhưng thiếu số tiền hoặc mã giao dịch")
		}
		return paid(q.Ref, res.Amount, res.ZPTransID), nil
	case 3:
		r.Status = gateway.StatusPending
		return r, nil
	case 2:
		// return_code 2 gồm cả lỗi của chính lệnh truy vấn (sai chữ ký, quá tải,
		// bảo trì), nên chỉ kết luận với các mã nói về đơn hàng.
		switch res.SubReturnCode {
		case -101:
			r.Status = gateway.StatusNotFound
			return r, nil
		case -54: // đơn hết hạn
			r.Status = gateway.StatusFailed
			return r, nil
		case -63, -217, -332, -333, -1330, -1331, -1332, -1333, -1340, -1341, -1342, -1343:
			// Một lần trả không thành (thiếu tiền, quá hạn mức, lỗi ngân hàng); đơn còn hạn thì khách trả lại được.
			r.Status = gateway.StatusPending
			return r, nil
		}
	}
	return gateway.Result{}, res.rejection()
}

func (p *Provider) call(ctx context.Context, cfg gateway.Config, op string, body map[string]any) (r response, err error) {
	if err := errors.Join(p.checkEndpoint(cfg.Get("endpoint")), checkAppID(cfg.Get("app_id"))); err != nil {
		return r, err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return r, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Get("endpoint")+"/v2/"+op, bytes.NewReader(b))
	if err != nil {
		return r, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return r, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return r, fmt.Errorf("ZaloPay trả HTTP %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponse)).Decode(&r); err != nil || r.ReturnCode == 0 {
		return r, errors.New("ZaloPay trả nội dung không hợp lệ")
	}
	return r, nil
}
