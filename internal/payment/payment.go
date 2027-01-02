package payment

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	defaultExpiry = 30 * time.Minute
	minExpiry     = 5 * time.Minute
	maxExpiry     = 24 * time.Hour
	maxAttempts   = 10

	// attemptPrefix dành riêng cho request_id của các lần thử thuộc một thanh toán.
	attemptPrefix = "pay:"

	FlowHosted = "hosted" // khách chọn cổng trên trang của core
	FlowDirect = "direct" // ứng dụng tự dựng giao diện: một kênh, một lần thử
	FlowCard   = "card"   // trừ thẻ đã lưu

	// AckGrace: quá thời gian này mà merchant chưa báo đã cộng credit thì cảnh báo.
	AckGrace = 15 * time.Minute
)

// Payment là một khoản merchant cần thu. Khách có thể thử nhiều kênh; mỗi lần thử là
// một Transaction. Tiền vào thẳng tài khoản của merchant, không cộng vào ví nào.
type Payment struct {
	ID, MerchantID          int64
	UID, RequestID          string
	AccountRef              string
	Amount                  int64
	Currency, Description   string
	ReturnURL, OnlyChannel  string
	Status, FailureReason   string
	Flow, LinkUID           string
	Next                    *NextAction
	CardUID, AutopayUID     string
	PaidAt                  *time.Time
	DuplicateAmount         int64
	Refunded                int64 // đã trả lại cho khách qua cổng, gồm cả khoản trả trùng
	Credit                  *Credit
	CreditReturned          int64 // phần credit phải thu lại vì tiền đã trả lại khách
	AnonymizedAt            *time.Time
	Disputes                []Dispute
	CreditAckedAt           *time.Time
	DuplicateResolvedAt     *time.Time
	ExpiresAt, CreatedAt    time.Time
	PaidAmount              *int64
	PaidChannel, PaidRef    string
	PaidTxnID, MerchantName string

	checkoutURL  string
	connectionID int64
}

const paymentSelect = `SELECT p.id, p.merchant_id, p.uid, p.request_id, p.account_ref, p.amount, p.currency, p.description, p.return_url, p.channel,
	p.status, p.failure_reason, coalesce(k.uid,''), coalesce(a.uid,''), p.paid_at, p.duplicate_amount, p.credit_amount, p.credit_unit, coalesce(r.uid,''),
	p.credit_acked_at, p.duplicate_resolved_at, p.expires_at, p.created_at, t.paid_amount, coalesce(c.code,''), coalesce(t.ref,''), coalesce(t.provider_txn_id,''), m.name, CASE WHEN p.card_id IS NOT NULL THEN 'card' ELSE p.flow END, coalesce(l.uid,''),
	(SELECT coalesce(sum(f.amount),0)::bigint FROM refunds f WHERE f.payment_id = p.id AND f.status = 'succeeded'), coalesce(p.connection_id,0), p.credit_returned, p.anonymized_at,
	(SELECT jsonb_agg(jsonb_build_object('id', d.provider_dispute_id, 'transaction_ref', dt.ref, 'status', d.status, 'amount', d.amount, 'currency', d.currency, 'reason', d.reason,
		'respond_by', d.respond_by, 'credit_change', d.credit_change, 'created_at', d.created_at) ORDER BY d.id) FROM disputes d JOIN transactions dt ON dt.id = d.transaction_id WHERE d.payment_id = p.id)
	FROM payments p JOIN merchants m ON m.id = p.merchant_id LEFT JOIN cards k ON k.id = p.card_id LEFT JOIN autopays a ON a.id = p.autopay_id
	LEFT JOIN credit_rules r ON r.id = p.credit_rule_id LEFT JOIN transactions t ON t.id = p.paid_transaction_id LEFT JOIN channels c ON c.id = t.channel_id
	LEFT JOIN payment_links l ON l.id = p.link_id `

func (s *Service) scanPayment(row pgx.Row) (p Payment, err error) {
	var c Credit
	err = row.Scan(&p.ID, &p.MerchantID, &p.UID, &p.RequestID, &p.AccountRef, &p.Amount, &p.Currency, &p.Description, &p.ReturnURL, &p.OnlyChannel,
		&p.Status, &p.FailureReason, &p.CardUID, &p.AutopayUID, &p.PaidAt, &p.DuplicateAmount, &c.Amount, &c.Unit, &c.RuleID,
		&p.CreditAckedAt, &p.DuplicateResolvedAt, &p.ExpiresAt, &p.CreatedAt, &p.PaidAmount, &p.PaidChannel, &p.PaidRef, &p.PaidTxnID, &p.MerchantName, &p.Flow, &p.LinkUID, &p.Refunded, &p.connectionID, &p.CreditReturned, &p.AnonymizedAt, &p.Disputes)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errf(CodeNotFound, "không có thanh toán này")
	}
	if c.Amount > 0 {
		p.Credit = &c
	}
	if p.Status == "pending" && p.Flow == FlowHosted {
		p.checkoutURL = s.publicURL + "/pay/" + p.UID
	}
	return p, err
}

// NextAction là việc khách cần làm khi ứng dụng tự dựng giao diện: mở URL của cổng, hoặc
// quét mã QR vẽ từ QRData nếu cổng có trả.
type NextAction struct {
	URL       string    `json:"url"`
	QRData    string    `json:"qr_data,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// PaymentView là dạng JSON công khai, dùng chung cho API và webhook gửi đi.
type PaymentView struct {
	ID              string      `json:"id"`
	RequestID       string      `json:"request_id"`
	Status          string      `json:"status"`
	Flow            string      `json:"flow"`
	Amount          int64       `json:"amount"`
	Currency        string      `json:"currency"`
	PaidAmount      *int64      `json:"paid_amount"`
	AccountRef      string      `json:"account_ref,omitempty"`
	Description     string      `json:"description"`
	Credit          *Credit     `json:"credit"`
	CreditAckedAt   *time.Time  `json:"credit_acked_at,omitempty"`
	CreditReturned  int64       `json:"credit_returned,omitempty"`
	CheckoutURL     string      `json:"checkout_url,omitempty"`
	NextAction      *NextAction `json:"next_action,omitempty"`
	LinkID          string      `json:"link_id,omitempty"`
	Channel         string      `json:"channel,omitempty"`
	TransactionRef  string      `json:"transaction_ref,omitempty"`
	ProviderTxnID   string      `json:"provider_txn_id,omitempty"`
	DuplicateAmount int64       `json:"duplicate_amount,omitempty"`
	RefundedAmount  int64       `json:"refunded_amount,omitempty"`
	Disputes        []Dispute   `json:"disputes,omitempty"`
	FailureReason   string      `json:"failure_reason,omitempty"`
	CardID          string      `json:"card_id,omitempty"`
	AutopayID       string      `json:"autopay_id,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	ExpiresAt       time.Time   `json:"expires_at"`
	PaidAt          *time.Time  `json:"paid_at"`
}

func (p Payment) View() PaymentView {
	return PaymentView{p.UID, p.RequestID, p.Status, p.Flow, p.Amount, p.Currency, p.PaidAmount, p.AccountRef, p.Description, p.Credit, p.CreditAckedAt, p.CreditReturned,
		p.checkoutURL, p.Next, p.LinkUID, p.PaidChannel, p.PaidRef, p.PaidTxnID, p.DuplicateAmount, p.Refunded, p.Disputes, p.FailureReason, p.CardUID, p.AutopayUID, p.CreatedAt, p.ExpiresAt, p.PaidAt}
}

type PaymentRequest struct {
	RequestID   string         `json:"request_id"`
	Amount      int64          `json:"amount"`
	Currency    string         `json:"currency"`
	AccountRef  string         `json:"account_ref"` // mã khách bên merchant; bắt buộc khi dùng thẻ đã lưu
	Description string         `json:"description"`
	ReturnURL   string         `json:"return_url"`
	Channel     string         `json:"channel"`    // chỉ cho trả qua kênh này; trống là khách tự chọn
	ExpiresIn   int64          `json:"expires_in"` // giây, mặc định 30 phút
	CardID      string         `json:"card_id"`    // trừ ngay thẻ đã lưu, khách không cần thao tác
	Credit      *CreditRequest `json:"credit"`     // có mặt là thanh toán này đổi ra credit
	// omitempty để yêu cầu không dùng trường này giữ nguyên mã băm như bản trước.
	Flow     string `json:"flow,omitempty"`
	ClientIP string `json:"client_ip,omitempty"` // IP của khách, chỉ dùng với direct vì khách không mở trang của core

	autopayID, linkID int64
	invoice           bool // tiền gói: quay về trang quản trị của app, không phải trang của merchant
}

// CreditRequest: để trống cả hai thì tính theo quy tắc; merchant tự tính thì điền cả hai.
type CreditRequest struct {
	Amount int64  `json:"amount"`
	Unit   string `json:"unit"`
}

// checkReturnOrigin chỉ cho khách quay về trang merchant đã khai, để không ai mượn tên
// miền thanh toán dẫn khách sang trang giả. strict=false bỏ qua khi merchant chưa khai gì.
func (s *Service) checkReturnOrigin(ctx context.Context, merchantID int64, raw string) error {
	if raw == "" {
		return nil
	}
	if err := checkReturnURL(raw); err != nil {
		return err
	}
	var allowed []string
	if err := s.db.QueryRow(ctx, `SELECT return_origins FROM merchants WHERE id=$1`, merchantID).Scan(&allowed); err != nil {
		return err
	}
	u, _ := url.Parse(raw)
	if u.User != nil || !slices.Contains(allowed, origin(u)) {
		return errf(CodeInvalid, "return_url phải thuộc tên miền đã khai trong phần Tích hợp")
	}
	return nil
}

// plainHost: tên miền còn được ghép vào header CSP nên không nhận ký tự lạ. Tên miền tiếng Việt phải ở dạng xn--.
var plainHost = regexp.MustCompile(`^[a-z0-9.-]+(:\d+)?$`)

func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

const maxOrigins = 20

// SetReturnOrigins nhận dạng https://shop.example; http chỉ cho máy đang phát triển.
func (s *Service) SetReturnOrigins(ctx context.Context, by audit.Actor, merchantID int64, raw []string) error {
	out := []string{}
	for _, v := range raw {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Host == "" || !checkOrigin(u) || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
			return errf(CodeInvalid, "%q không hợp lệ: cần dạng https://shop.example, không kèm đường dẫn", v)
		}
		if o := origin(u); !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	if len(out) > maxOrigins {
		return errf(CodeInvalid, "tối đa %d tên miền", maxOrigins)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE merchants SET return_origins=$2 WHERE id=$1`, merchantID, out); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "return_origins.set", "return_url", strings.Join(out, ", "))
	})
}

// Integration là cấu hình tích hợp của merchant.
type Integration struct {
	EmbedEnabled  bool
	ReturnOrigins []string
}

func (s *Service) Integration(ctx context.Context, merchantID int64) (i Integration, err error) {
	err = s.db.QueryRow(ctx, `SELECT embed_enabled, return_origins FROM merchants WHERE id=$1`, merchantID).Scan(&i.EmbedEnabled, &i.ReturnOrigins)
	return i, err
}

// SetEmbed cho nhúng trang thanh toán vào các tên miền quay về đã khai.
func (s *Service) SetEmbed(ctx context.Context, by audit.Actor, merchantID int64, on bool) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE merchants SET embed_enabled=$2 WHERE id=$1 AND (NOT $2 OR return_origins <> '{}')`, merchantID, on)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errf(CodeInvalid, "hãy khai tên miền được phép trước khi cho nhúng")
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.embed", fmt.Sprint(on), "")
	})
}

// CreatePayment tạo một khoản cần thu. created=false: request_id đã có, trả lại khoản cũ.
func (s *Service) CreatePayment(ctx context.Context, caller Caller, r PaymentRequest) (p Payment, created bool, err error) {
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("currency", r.Currency, 3, true), checkText("account_ref", r.AccountRef, 100, r.CardID != ""),
		checkText("description", r.Description, 200, false), checkText("channel", r.Channel, 50, false), checkText("card_id", r.CardID, 50, false)); err != nil {
		return p, false, errf(CodeInvalid, "%s", err.Error())
	}
	if r.autopayID == 0 && strings.HasPrefix(r.RequestID, autopayPrefix) {
		return p, false, errf(CodeInvalid, "request_id không được bắt đầu bằng %q", autopayPrefix)
	}
	if r.linkID == 0 && strings.HasPrefix(r.RequestID, linkPrefix) {
		return p, false, errf(CodeInvalid, "request_id không được bắt đầu bằng %q", linkPrefix)
	}
	direct := r.Flow == FlowDirect
	switch {
	case r.Flow != "" && r.Flow != FlowHosted && !direct:
		return p, false, errf(CodeInvalid, "flow phải là hosted hoặc direct")
	case r.Flow != "" && r.CardID != "":
		return p, false, errf(CodeInvalid, "flow không dùng cùng card_id")
	case direct && r.Channel == "":
		return p, false, errf(CodeInvalid, "flow direct cần channel; danh sách kênh ở GET /channels")
	case direct && r.ExpiresIn != 0:
		return p, false, errf(CodeInvalid, "flow direct dùng hạn của cổng, không nhận expires_in")
	case !direct && r.ClientIP != "":
		return p, false, errf(CodeInvalid, "client_ip chỉ dùng với flow direct")
	}
	if r.ClientIP != "" {
		if _, err := netip.ParseAddr(r.ClientIP); err != nil {
			return p, false, errf(CodeInvalid, "client_ip không hợp lệ")
		}
	}
	if r.Amount <= 0 || r.Amount > maxAmount {
		return p, false, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return p, false, err
	}
	hash := sha256.Sum256(raw)
	if p, err = s.samePayment(ctx, caller, r.RequestID, hash[:]); !IsCode(err, CodeNotFound) {
		if err == nil && p.Status == "pending" && p.Flow != FlowHosted { // lần trước có thể dừng trước khi kịp gọi cổng
			p, err = s.runAttempt(ctx, p, r.ClientIP)
		}
		return p, false, err
	}

	ttl := defaultExpiry
	if r.ExpiresIn != 0 {
		if ttl = time.Duration(r.ExpiresIn) * time.Second; r.ExpiresIn < 0 || r.ExpiresIn > int64(maxExpiry/time.Second) || ttl < minExpiry {
			return p, false, errf(CodeInvalid, "expires_in phải từ %d đến %d giây", int(minExpiry.Seconds()), int(maxExpiry.Seconds()))
		}
	}
	if direct {
		ttl = paymentTTL
	}
	if !r.invoice {
		if err := s.checkReturnOrigin(ctx, caller.MerchantID, r.ReturnURL); err != nil {
			return p, false, err
		}
	}
	flow := cmp.Or(r.Flow, FlowHosted)
	var card Card
	if r.CardID != "" {
		if card, err = s.GetCard(ctx, caller.MerchantID, r.CardID); err != nil {
			return p, false, err
		}
		switch {
		case card.AccountRef != r.AccountRef:
			return p, false, errf(CodeNotFound, "tài khoản này không có thẻ %s", r.CardID)
		case card.Status != CardActive:
			return p, false, errf(CodeInvalid, "thẻ chưa lưu xong hoặc đã gỡ")
		case r.Channel != "" && r.Channel != card.Channel:
			return p, false, errf(CodeInvalid, "thẻ này thuộc kênh %s", card.Channel)
		}
		r.Channel = card.Channel
	}
	if _, err := s.payable(ctx, caller.MerchantID, r.Amount, r.Currency, r.Channel); err != nil {
		return p, false, err
	}
	var credit Credit
	var ruleID int64
	if r.Credit != nil {
		if r.Credit.Amount == 0 && r.Credit.Unit == "" {
			credit, ruleID, err = s.QuoteCredit(ctx, caller.MerchantID, r.Amount, r.Currency)
		} else if credit, err = (Credit{Amount: r.Credit.Amount, Unit: r.Credit.Unit}), nil; credit.Amount <= 0 || credit.Amount > maxAmount || checkText("credit.unit", credit.Unit, 30, true) != nil {
			err = errf(CodeInvalid, "credit cần cả amount lớn hơn 0 và unit, hoặc để {} để tính theo quy tắc")
		}
		if err != nil {
			return p, false, err
		}
	}
	uid := "pay_" + rand.Text()
	now := time.Now()
	var id int64
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if r.CardID != "" {
			if err := chargeLimit(ctx, tx, caller, r.Currency, r.Amount); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO payments (merchant_id, api_key_id, uid, request_id, request_hash, account_ref, amount, currency, description,
			return_url, channel, card_id, autopay_id, credit_amount, credit_unit, credit_rule_id, expires_at, created_at, flow, link_id, connection_id)
		VALUES ($1,nullif($2::bigint,0),$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12::bigint,0),nullif($13::bigint,0),$14,$15,nullif($16::bigint,0),$17,$18,$19,nullif($20::bigint,0),nullif($21::bigint,0))
		ON CONFLICT ON CONSTRAINT payments_request_key DO NOTHING RETURNING id`,
			caller.MerchantID, caller.APIKeyID, uid, r.RequestID, hash[:], r.AccountRef, r.Amount, r.Currency, r.Description,
			r.ReturnURL, r.Channel, card.ID, r.autopayID, credit.Amount, credit.Unit, ruleID, now.Add(ttl), now, flow, r.linkID, caller.ConnectionID).Scan(&id); err != nil {
			return err
		}
		if err := notClosing(ctx, tx, caller.MerchantID); err != nil {
			return err
		}
		return planLimit(ctx, tx, caller.MerchantID, r.Currency, r.Amount)
	})
	if errors.Is(err, pgx.ErrNoRows) { // yêu cầu cùng request_id vừa thắng
		p, err = s.samePayment(ctx, caller, r.RequestID, hash[:])
		return p, false, err
	}
	if err != nil {
		return p, false, err
	}
	if p, err = s.payment(ctx, `p.id=$1`, id); err == nil && p.Flow != FlowHosted {
		p, err = s.runAttempt(ctx, p, r.ClientIP)
	}
	return p, true, err
}

func (s *Service) samePayment(ctx context.Context, caller Caller, requestID string, hash []byte) (Payment, error) {
	p, err := s.payment(ctx, `p.merchant_id=$1 AND p.request_id=$2`, caller.MerchantID, requestID)
	if err != nil {
		return p, err
	}
	var same bool
	if err := s.db.QueryRow(ctx, `SELECT request_hash = $2 FROM payments WHERE id=$1`, p.ID, hash).Scan(&same); err != nil {
		return p, err
	}
	if !same || (caller.ConnectionID != 0 && p.connectionID != caller.ConnectionID) {
		return Payment{}, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return p, nil
}

func (s *Service) payment(ctx context.Context, where string, args ...any) (Payment, error) {
	return s.scanPayment(s.db.QueryRow(ctx, paymentSelect+`WHERE `+where, args...))
}

func (s *Service) GetPayment(ctx context.Context, merchantID int64, uid string) (Payment, error) {
	p, err := s.payment(ctx, `p.merchant_id=$1 AND p.uid=$2`, merchantID, uid)
	if err != nil {
		return p, err
	}
	return p, s.loadNext(ctx, &p)
}

// loadNext điền link hoặc mã QR đang chờ khách trả của thanh toán direct.
func (s *Service) loadNext(ctx context.Context, p *Payment) error {
	if p.Flow != FlowDirect || p.Status != "pending" {
		return nil
	}
	var n NextAction
	err := s.db.QueryRow(ctx, `SELECT pay_url, qr_data, expires_at FROM transactions WHERE payment_id=$1 AND status='pending' AND pay_url <> ''`, p.ID).Scan(&n.URL, &n.QRData, &n.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) { // đang gọi cổng
		return nil
	}
	if err == nil {
		p.Next = &n
	}
	return err
}

// payable trả các kênh thu được số tiền này. only khác rỗng thì chỉ xét kênh đó.
func (s *Service) payable(ctx context.Context, merchantID, amount int64, currency, only string) ([]Channel, error) {
	all, err := s.ListChannels(ctx, merchantID, false)
	if err != nil {
		return nil, err
	}
	var out []Channel
	var least, most int64 // mức gần nhất mà khách có thể trả
	for _, c := range all {
		if (only != "" && c.Code != only) || c.Currency != currency {
			continue
		}
		if _, ok := s.providers[c.Provider]; !ok {
			continue
		}
		if amount < c.MinAmount {
			if least == 0 || c.MinAmount < least {
				least = c.MinAmount
			}
			continue
		}
		if amount > c.MaxAmount {
			most = max(most, c.MaxAmount)
			continue
		}
		out = append(out, c)
	}
	switch {
	case len(out) > 0:
		return out, nil
	case least > 0 && most > 0:
		return nil, errf(CodeOutOfRange, "số tiền phải tối đa %s hoặc tối thiểu %s", FormatMoney(most, currency), FormatMoney(least, currency))
	case least > 0:
		return nil, errf(CodeOutOfRange, "số tiền tối thiểu là %s", FormatMoney(least, currency))
	case most > 0:
		return nil, errf(CodeOutOfRange, "số tiền tối đa là %s", FormatMoney(most, currency))
	case only != "":
		return nil, errf(CodeDisabled, "kênh %s không có, đang tắt hoặc không nhận %s", only, currency)
	}
	return nil, errf(CodeDisabled, "chưa có kênh nào đang bật nhận %s", currency)
}

// runAttempt trừ thẻ đã lưu hoặc xin link của kênh đã chọn, đúng một lần cho mỗi thanh toán:
// request_id của lần thử cố định nên gọi lại không sinh lần thử thứ hai.
func (s *Service) runAttempt(ctx context.Context, p Payment, clientIP string) (Payment, error) {
	ctx = context.WithoutCancel(ctx)
	_, _, err := s.createTx(ctx, p.MerchantID, attempt{RequestID: attemptPrefix + p.UID + ":1", AccountRef: p.AccountRef,
		Amount: p.Amount, Description: p.Description, Channel: p.OnlyChannel, CardID: p.CardUID, ClientIP: clientIP, paymentID: p.ID})
	if pe, ok := errors.AsType[*Error](err); ok { // không tạo được lần thử, ví dụ thẻ vừa bị gỡ
		if err := s.failPayment(ctx, p.ID, pe.Code); err != nil {
			return p, err
		}
	} else if err != nil {
		return p, err
	}
	p, err = s.payment(ctx, `p.id=$1`, p.ID)
	if err != nil {
		return p, err
	}
	return p, s.loadNext(ctx, &p)
}

// failPayment chỉ dùng khi chắc chắn không có lần thử nào.
func (s *Service) failPayment(ctx context.Context, id int64, reason string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE payments p SET status='failed', failure_reason=$2 WHERE id=$1 AND status='pending'
			AND NOT EXISTS (SELECT 1 FROM transactions t WHERE t.payment_id = p.id)`, id, reason)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.notifyPayment(ctx, tx, id, 0, "payment.failed")
	})
}

func (s *Service) notifyPayment(ctx context.Context, tx pgx.Tx, id, txID int64, typ string) error {
	p, err := s.scanPayment(tx.QueryRow(ctx, paymentSelect+`WHERE p.id=$1`, id))
	if err != nil {
		return err
	}
	return notify.Enqueue(ctx, tx, p.MerchantID, p.connectionID, txID, typ, p.View())
}

// attemptChanged cập nhật thanh toán khi một lần thử của nó đổi trạng thái. Chạy trong
// cùng transaction; luôn khoá giao dịch trước, thanh toán sau.
func (s *Service) attemptChanged(ctx context.Context, tx pgx.Tx, t Transaction, to string) error {
	var status, flow string
	var amount, ruleID, creditAmount int64
	if err := tx.QueryRow(ctx, `SELECT p.status, p.amount, CASE WHEN p.card_id IS NOT NULL THEN 'card' ELSE p.flow END, coalesce(p.credit_rule_id,0), p.credit_amount FROM payments p WHERE p.id=$1 FOR UPDATE`, t.paymentID).
		Scan(&status, &amount, &flow, &ruleID, &creditAmount); err != nil {
		return err
	}
	if to == "paid" {
		if status == "paid" { // khách trả hai lần: tiền đã về merchant, cần hoàn cho khách
			if _, err := tx.Exec(ctx, `UPDATE payments SET duplicate_amount = duplicate_amount + $2, duplicate_resolved_at = NULL WHERE id=$1`, t.paymentID, *t.PaidAmount); err != nil {
				return err
			}
			return s.notifyPayment(ctx, tx, t.paymentID, t.ID, "payment.duplicate")
		}
		if creditAmount > 0 && *t.PaidAmount != amount { // người duyệt đã nhận số tiền lệch
			creditAmount = 0
			if ruleID != 0 {
				r, err := scanCreditRule(tx.QueryRow(ctx, creditRuleSelect+`WHERE id=$1`, ruleID))
				if err != nil {
					return err
				}
				if creditAmount, err = r.Compute(*t.PaidAmount); err != nil {
					creditAmount = 0
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE payments SET status='paid', failure_reason='', paid_transaction_id=$2, paid_at=now(), credit_amount=$3 WHERE id=$1`,
			t.paymentID, t.ID, creditAmount); err != nil {
			return err
		}
		return s.notifyPayment(ctx, tx, t.paymentID, t.ID, "payment.paid")
	}
	next := ""
	switch {
	case status == "paid":
	case to == "review" && status != "review": // tiền về nhưng lệch, chờ người duyệt
		next = "review"
	case status == "review" && t.FailureReason == reasonRejected:
		next = "failed"
	case flow != FlowHosted && status == "pending": // không có trang nào để khách thử lại
		next = to
	}
	if next == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE payments SET status=$2, failure_reason=$3 WHERE id=$1`, t.paymentID, next, t.FailureReason); err != nil {
		return err
	}
	return s.notifyPayment(ctx, tx, t.paymentID, t.ID, "payment."+next)
}

// ExpirePayments đóng các thanh toán quá hạn mà không còn lần thử nào đang chờ kết quả.
func (s *Service) ExpirePayments(ctx context.Context) (n int, err error) {
	ctx = store.System(ctx)
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE payments SET status='expired' WHERE id IN (
			SELECT p.id FROM payments p WHERE p.status='pending' AND p.expires_at <= now() - interval '1 minute'
			AND NOT EXISTS (SELECT 1 FROM transactions t WHERE t.payment_id = p.id AND t.status IN ('pending','review'))
			ORDER BY p.expires_at LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		for _, id := range ids {
			if err := s.notifyPayment(ctx, tx, id, 0, "payment.expired"); err != nil {
				return err
			}
		}
		n = len(ids)
		return err
	})
	return n, err
}

// Attempts trả các lần thử của một thanh toán, mới nhất trước.
func (s *Service) Attempts(ctx context.Context, paymentID int64) ([]Transaction, error) {
	rows, err := s.db.Query(ctx, txSelect+`WHERE t.payment_id=$1 ORDER BY t.id DESC`, paymentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) { return scanTx(r) })
}

// Checkout là dữ liệu trang chọn cách thanh toán. Ai có đường dẫn đều mở được.
type Checkout struct {
	Payment
	Channels []Channel
	Trouble  map[int64]bool // kênh đang không mở được trang thanh toán, đã xếp xuống cuối
	Waiting  string         // mã lần thử đang chờ cổng xác nhận, rỗng nếu không có
	Failed   bool           // lần thử gần nhất thất bại
	EmbedOn  []string       // các tên miền được nhúng trang này, rỗng là không cho nhúng
	NewShop  string         // tên miền merchant chưa duyệt đã khai, rỗng nếu đã duyệt
}

func (c Checkout) Open() bool { return c.Status == "pending" && time.Now().Before(c.ExpiresAt) }

func (s *Service) Checkout(ctx context.Context, uid string) (c Checkout, err error) {
	if ctx, err = s.owned(ctx, "payments", "uid", uid); err != nil {
		return c, err
	}
	if c.Payment, err = s.payment(ctx, `p.uid=$1 AND m.enabled`, uid); err != nil {
		return c, err
	}
	if c.Flow != FlowHosted {
		return c, errf(CodeNotFound, "thanh toán này không cần khách thao tác")
	}
	if err := s.db.QueryRow(ctx, `SELECT CASE WHEN embed_enabled THEN return_origins ELSE '{}' END, CASE WHEN approved_at IS NULL THEN replace(website,'https://','') ELSE '' END FROM merchants WHERE id=$1`, c.MerchantID).Scan(&c.EmbedOn, &c.NewShop); err != nil {
		return c, err
	}
	ts, err := s.Attempts(ctx, c.ID)
	if err != nil {
		return c, err
	}
	c.Failed = len(ts) > 0 && ts[0].Status == "failed"
	if i := slices.IndexFunc(ts, func(t Transaction) bool { return t.Status == "pending" }); i >= 0 {
		c.Waiting = ts[i].Ref
	}
	if c.Open() {
		if c.Channels, err = s.payable(ctx, c.MerchantID, c.Amount, c.Currency, c.OnlyChannel); IsCode(err, CodeDisabled) || IsCode(err, CodeOutOfRange) {
			err = nil // trang vẫn hiện, báo là chưa có cách trả
		}
		if c.Trouble = s.troubled(ctx, c.Channels); len(c.Trouble) > 0 {
			slices.SortStableFunc(c.Channels, func(a, b Channel) int { return boolInt(c.Trouble[a.ID]) - boolInt(c.Trouble[b.ID]) })
		}
	}
	return c, err
}

// troubled trả các kênh đang hỏng: bộ giám sát vừa thấy cổng không trả lời, hoặc ba lần gần nhất của chính kênh đều
// không mở được. Kênh hỏng chỉ bị xếp xuống cuối chứ không ẩn, nên đoán sai không làm khách hết cách trả, và chỉ cần
// một lần mở được là về chỗ cũ.
func (s *Service) troubled(ctx context.Context, chs []Channel) map[int64]bool {
	ids := make([]int64, len(chs))
	for i, c := range chs {
		ids[i] = c.ID
	}
	// Sự cố của cổng thuộc cả hệ thống nên phải đọc ngoài phạm vi một merchant. Chỉ lấy số của đúng các kênh trên.
	rows, _ := s.db.Query(store.System(ctx), `SELECT c.id FROM channels c WHERE c.id = ANY($1) AND (
		EXISTS (SELECT 1 FROM incidents i WHERE i.merchant_id IS NULL AND i.kind='provider' AND i.subject=c.provider AND i.ended_at IS NULL AND i.seen_at > now()-interval '10 minutes')
		OR (SELECT count(*) = 3 AND bool_and(r.failed) FROM (SELECT t.failure_reason='create_failed' failed FROM transactions t
			WHERE t.channel_id=c.id AND coalesce(t.paid_at, t.created_at) > now()-interval '1 hour' ORDER BY coalesce(t.paid_at, t.created_at) DESC LIMIT 3) r))`, ids)
	bad, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil { // thứ tự kênh không đáng để làm hỏng trang thanh toán
		s.log.Error("không xét được kênh đang hỏng", "err", err)
	}
	out := map[int64]bool{}
	for _, id := range bad {
		out[id] = true
	}
	return out
}

// StartPayment mở một lần thử qua kênh khách chọn và trả link của cổng. payURL rỗng: không
// còn gì để trả, trang thanh toán sẽ hiện trạng thái mới.
func (s *Service) StartPayment(ctx context.Context, uid, channel, clientIP string) (payURL string, err error) {
	if ctx, err = s.owned(ctx, "payments", "uid", uid); err != nil {
		return "", err
	}
	c, err := s.Checkout(ctx, uid)
	if err != nil || !c.Open() {
		return "", err
	}
	if !slices.ContainsFunc(c.Channels, func(ch Channel) bool { return ch.Code == channel }) {
		return "", errf(CodeDisabled, "cách thanh toán này hiện không dùng được")
	}
	ts, err := s.Attempts(ctx, c.ID)
	if err != nil {
		return "", err
	}
	ctx = context.WithoutCancel(ctx)
	for _, t := range ts {
		if t.Status != "pending" {
			continue
		}
		if t.ChannelCode == channel && time.Until(t.ExpiresAt) > time.Minute {
			if t.PayURL != "" { // dùng lại, để khách bấm nhiều lần không có nhiều đơn cùng trả được
				return t.PayURL, nil
			}
			if time.Since(t.CreatedAt) < providerTimeout {
				return "", errf(CodeProvider, "đang mở trang thanh toán, hãy thử lại sau vài giây")
			}
		}
		// Đổi sang kênh khác: hỏi lại lần trước, kẻo khách đã trả rồi mà chưa có webhook.
		if t, err = s.OnReturn(ctx, t.Ref); err != nil {
			return "", err
		}
		if t.Status == "paid" || t.Status == "review" {
			return "", nil
		}
	}
	if len(ts) >= maxAttempts {
		return "", errf(CodeInvalid, "đã thử quá nhiều lần, hãy tạo đơn mới")
	}
	t, _, err := s.createTx(ctx, c.MerchantID, attempt{RequestID: fmt.Sprintf("%s%s:%d", attemptPrefix, c.UID, len(ts)+1),
		AccountRef: c.AccountRef, Channel: channel, Amount: c.Amount, Description: c.Description, ClientIP: clientIP, paymentID: c.ID})
	if IsCode(err, CodeConflict) || (err == nil && t.PayURL == "") { // hai lần bấm cùng lúc
		return "", errf(CodeProvider, "đang mở trang thanh toán, hãy thử lại sau vài giây")
	}
	return t.PayURL, err
}

type PaymentFilter struct {
	Status, After string
	Search        string // khớp chính xác mã thanh toán, mã yêu cầu, mã khách hoặc mã link
	Unacked       bool   // đã trả tiền nhưng merchant chưa báo đã cộng credit
	Duplicate     bool
	Disputed      bool  // đang bị khiếu nại
	Refunds       bool  // có lần hoàn chưa rõ kết quả sau một ngày
	Connection    int64 // khác 0: chỉ của website này
	Limit         int
}

func (s *Service) ListPayments(ctx context.Context, merchantID int64, f PaymentFilter) ([]Payment, error) {
	var before *int64
	if f.After != "" {
		p, err := s.GetPayment(ctx, merchantID, f.After)
		if err != nil {
			return nil, err
		}
		before = &p.ID
	}
	rows, err := s.db.Query(ctx, paymentSelect+`WHERE p.merchant_id=$1 AND ($2 = '' OR p.status=$2) AND ($3 = '' OR $3 IN (p.uid, p.request_id, p.account_ref, l.uid))
		AND (NOT $4 OR (p.status='paid' AND p.credit_amount > 0 AND p.credit_acked_at IS NULL)) AND (NOT $5 OR (p.duplicate_amount > 0 AND p.duplicate_resolved_at IS NULL))
		AND ($6::bigint IS NULL OR p.id < $6) AND (NOT $8 OR EXISTS (SELECT 1 FROM refunds f WHERE f.payment_id=p.id AND f.status='pending' AND f.created_at < now() - make_interval(secs => $9)))
		AND ($10::bigint = 0 OR p.connection_id=$10) AND (NOT $11 OR EXISTS (SELECT 1 FROM disputes d WHERE d.payment_id=p.id AND d.status IN ('inquiry','open')))
		ORDER BY p.id DESC LIMIT $7`, merchantID, f.Status, f.Search, f.Unacked, f.Duplicate, before, f.Limit, f.Refunds, refundStale.Seconds(), f.Connection, f.Disputed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) { return s.scanPayment(r) })
}

// AckCredit ghi nhận merchant đã cộng credit cho khách. Gọi lặp không sao.
func (s *Service) AckCredit(ctx context.Context, by audit.Actor, merchantID int64, uid string) (Payment, error) {
	return s.closeIssue(ctx, by, merchantID, uid, "payment.credit_ack", `credit_acked_at=now() WHERE credit_acked_at IS NULL`, func(p Payment) error {
		if p.Status != "paid" || p.Credit == nil {
			return errf(CodeInvalid, "thanh toán này chưa trả tiền hoặc không có credit")
		}
		return nil
	})
}

// ResolveDuplicate ghi nhận merchant đã hoàn cho khách khoản trả trùng.
func (s *Service) ResolveDuplicate(ctx context.Context, by audit.Actor, merchantID int64, uid string) (Payment, error) {
	return s.closeIssue(ctx, by, merchantID, uid, "payment.duplicate_resolved", `duplicate_resolved_at=now() WHERE duplicate_resolved_at IS NULL`, func(p Payment) error {
		if p.DuplicateAmount == 0 {
			return errf(CodeInvalid, "thanh toán này không bị trả trùng")
		}
		var busy bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refunds WHERE payment_id=$1 AND status='pending')`, p.ID).Scan(&busy); err != nil || busy {
			return cmp.Or(err, errf(CodeInvalid, "đang có lần hoàn qua cổng chưa xong, hãy chờ kết quả"))
		}
		return nil
	})
}

func (s *Service) closeIssue(ctx context.Context, by audit.Actor, merchantID int64, uid, action, set string, check func(Payment) error) (Payment, error) {
	p, err := s.GetPayment(ctx, merchantID, uid)
	if err != nil {
		return p, err
	}
	if err := check(p); err != nil {
		return p, err
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE payments SET `+set+` AND id=$1`, p.ID)
		if err != nil || tag.RowsAffected() == 0 || by.UserID == 0 { // API gọi rất nhiều, chỉ ghi nhật ký thao tác của người
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, action, uid, "")
	}); err != nil {
		return p, err
	}
	return s.GetPayment(ctx, merchantID, uid)
}

// Attention đếm các khoản cần người xem lại.
type Attention struct{ Unacked, Duplicate, Refunds, Disputes int }

func (s *Service) PaymentAttention(ctx context.Context, merchantID int64) (a Attention, err error) {
	err = s.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE credit_amount > 0 AND credit_acked_at IS NULL AND paid_at < now() - make_interval(secs => $2)),
		count(*) FILTER (WHERE duplicate_amount > 0 AND duplicate_resolved_at IS NULL),
		(SELECT count(*) FROM refunds WHERE merchant_id=$1 AND status='pending' AND created_at < now() - make_interval(secs => $3)),
		(SELECT count(*) FROM disputes WHERE merchant_id=$1 AND status IN ('inquiry','open'))
		FROM payments WHERE merchant_id=$1 AND status='paid'`, merchantID, AckGrace.Seconds(), refundStale.Seconds()).Scan(&a.Unacked, &a.Duplicate, &a.Refunds, &a.Disputes)
	return a, err
}
