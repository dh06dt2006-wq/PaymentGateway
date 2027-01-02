package zalopay

// Liên kết ví rồi trừ tiền khi khách vắng mặt (Auto Debit), theo
// https://docs.zalopay.vn/docs/guides/payment-acceptance/tokenization/wallet-token/.
// Merchant phải có hợp đồng Auto Debit với ZaloPay; chưa có thì bước liên kết bị từ chối.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.CardVault = (*Provider)(nil)

const bindingStatusOK = 1 // 3: khách đã gỡ, 4: bị khoá

type binding struct {
	AppID      json.Number `json:"app_id"`
	AppTransID string      `json:"app_trans_id"`
	BindingID  string      `json:"binding_id"`
	PayToken   string      `json:"pay_token"`
	Status     int         `json:"status"`
	Phone      string      `json:"masked_user_phone"`
}

var vn = time.FixedZone("ICT", 7*3600)

// bindingRef lấy lại mã thẻ từ app_trans_id dạng yymmdd_mã.
func bindingRef(transID string) (string, bool) {
	date, ref, ok := strings.Cut(transID, "_")
	return ref, ok && len(date) == 6 && strings.HasPrefix(ref, "card_")
}

// SetupCard tạo yêu cầu liên kết ví. identifier là mã thẻ trong app, không phải mã khách.
func (p *Provider) SetupCard(ctx context.Context, cfg gateway.Config, r gateway.CardSetup) (gateway.CardSession, error) {
	id, app := r.CreatedAt.In(vn).Format("060102")+"_"+r.Ref, cfg.Get("app_id")
	const data, kind, limit = "{}", "WALLET", "0" // 0: không đặt mức riêng, theo hạn mức của ví
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	a, err := p.call(ctx, cfg, "agreement/bind", map[string]any{"app_id": json.Number(app), "app_trans_id": id, "req_date": json.Number(now), "max_amount": json.Number(limit),
		"redirect_url": r.ReturnURL, "callback_url": r.NotifyURL, "binding_data": data, "binding_type": kind, "identifier": r.Ref,
		"mac": mac(cfg.Get("key1"), app, id, data, kind, r.Ref, limit, now)})
	if err != nil {
		return gateway.CardSession{}, err
	}
	if a.ReturnCode != 1 {
		return gateway.CardSession{}, a.rejection()
	}
	if u, err := url.Parse(a.BindingQRLink); err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".zalopay.vn") {
		return gateway.CardSession{}, errors.New("ZaloPay trả link liên kết ví không hợp lệ")
	}
	return gateway.CardSession{ID: id, URL: a.BindingQRLink}, nil
}

func (p *Provider) CardResult(ctx context.Context, cfg gateway.Config, id string) (gateway.CardResult, error) {
	ref, ok := bindingRef(id)
	if !ok {
		return gateway.CardResult{}, errors.New("mã liên kết ví không hợp lệ")
	}
	app, now := cfg.Get("app_id"), strconv.FormatInt(time.Now().UnixMilli(), 10)
	a, err := p.call(ctx, cfg, "agreement/query", map[string]any{"app_id": json.Number(app), "app_trans_id": id, "req_date": json.Number(now), "mac": mac(cfg.Get("key1"), app, id, now)})
	if err != nil {
		return gateway.CardResult{}, err
	}
	r := gateway.CardResult{Ref: ref, Status: gateway.StatusPending}
	switch {
	case a.ReturnCode == 3, a.ReturnCode == 2 && a.SubReturnCode == -101: // khách chưa xác nhận trong ví
		return r, nil
	case a.ReturnCode != 1:
		return gateway.CardResult{}, a.rejection()
	}
	var b binding
	if err := json.Unmarshal(a.Data, &b); err != nil || b.AppTransID != id {
		return gateway.CardResult{}, errors.New("ZaloPay trả thông tin liên kết không hợp lệ")
	}
	if b.Status != bindingStatusOK {
		r.Status = gateway.StatusFailed
		return r, nil
	}
	if b.BindingID == "" || b.PayToken == "" {
		return gateway.CardResult{}, errors.New("ZaloPay báo đã liên kết nhưng thiếu mã")
	}
	r.Status, r.Brand, r.Last4 = gateway.StatusPaid, "zalopay", b.Phone[max(0, len(b.Phone)-4):]
	r.Card = gateway.Card{Customer: ref + "/" + b.BindingID, Method: b.PayToken}
	return r, nil
}

// declined: ZaloPay nói rõ là không trừ tiền, và vì sao.
var declined = map[int]string{-101: "unlinked", -1002: "unlinked", -1007: "unlinked", -1011: "unlinked",
	-1009: "cannot_pay", -1010: "cannot_pay", -1013: "cannot_pay", -1019: "cannot_pay", -1800: "cannot_pay"}

func (p *Provider) ChargeCard(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest, c gateway.Card) (string, gateway.Result, error) {
	identifier, _, ok := strings.Cut(c.Customer, "/")
	if !ok {
		return "", gateway.Result{}, &gateway.Rejection{Code: "config", Message: "mã liên kết ví không hợp lệ"}
	}
	id, o, err := p.order(ctx, cfg, r)
	if err != nil { // mới tạo đơn, chưa gửi lệnh trừ nên chắc chắn chưa mất tiền
		return "", gateway.Result{}, &gateway.Rejection{Code: "order", Message: err.Error()}
	}
	if o.ZPTransToken == "" {
		return "", gateway.Result{}, &gateway.Rejection{Code: "order", Message: "ZaloPay không cấp mã trừ tiền cho đơn"}
	}
	app, now := cfg.Get("app_id"), strconv.FormatInt(time.Now().UnixMilli(), 10)
	a, err := p.call(ctx, cfg, "agreement/pay", map[string]any{"app_id": json.Number(app), "identifier": identifier, "zp_trans_token": o.ZPTransToken, "pay_token": c.Method,
		"req_date": json.Number(now), "mac": mac(cfg.Get("key1"), app, identifier, o.ZPTransToken, c.Method, now)})
	if err != nil {
		return "", gateway.Result{}, err
	}
	if a.ReturnCode == 2 {
		if code := declined[a.SubReturnCode]; code != "" {
			return id, gateway.Result{Ref: r.Ref, Status: gateway.StatusFailed, Currency: "VND", RawCode: code}, nil
		}
		switch a.SubReturnCode {
		case -401, -402, -1801: // tài liệu ghi rõ là khởi tạo không thành công
			return "", gateway.Result{}, a.rejection()
		}
		return "", gateway.Result{}, fmt.Errorf("ZaloPay chưa cho biết kết quả trừ tiền: %w", errors.New(a.rejection().Error()))
	}
	// Câu trả lời không có số tiền, nên lấy kết quả từ lệnh tra đơn.
	res, err := p.Query(ctx, cfg, gateway.QueryRequest{Ref: r.Ref})
	return id, res, err
}

func (p *Provider) RemoveCard(ctx context.Context, cfg gateway.Config, c gateway.Card) error {
	identifier, bindingID, ok := strings.Cut(c.Customer, "/")
	if !ok {
		return errors.New("mã liên kết ví không hợp lệ")
	}
	app, now := cfg.Get("app_id"), strconv.FormatInt(time.Now().UnixMilli(), 10)
	a, err := p.call(ctx, cfg, "agreement/unbind", map[string]any{"app_id": json.Number(app), "identifier": identifier, "binding_id": bindingID,
		"req_date": json.Number(now), "mac": mac(cfg.Get("key1"), app, identifier, bindingID, now)})
	if err != nil || a.ReturnCode == 1 || a.SubReturnCode == -101 { // -101: khách đã tự gỡ trong ví
		return err
	}
	return a.rejection()
}

// bindingHook: callback liên kết ví chỉ báo có thay đổi, kết quả được hỏi lại bằng CardResult.
func bindingHook(cfg gateway.Config, data string) (gateway.Result, error) {
	var b binding
	if err := json.Unmarshal([]byte(data), &b); err != nil {
		return gateway.Result{}, err
	}
	ref, ok := bindingRef(b.AppTransID)
	if b.AppID.String() != cfg.Get("app_id") || b.BindingID == "" {
		return gateway.Result{}, errors.New("sai app_id hoặc thiếu thông tin liên kết")
	}
	if !ok { // liên kết do hệ thống khác dùng chung app_id tạo ra
		return gateway.Result{Ref: b.AppTransID}, gateway.ErrIgnored
	}
	return gateway.Result{Ref: ref, CardSession: b.AppTransID}, nil
}
