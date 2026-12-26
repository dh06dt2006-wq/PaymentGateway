package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
)

const (
	defaultExpiry = 30 * time.Minute
	minExpiry     = 5 * time.Minute
	maxExpiry     = 24 * time.Hour
	maxAttempts   = 10

	// attemptPrefix dành riêng cho request_id của các lần thử thuộc một thanh toán.
	attemptPrefix = "pay:"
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
	CardUID, AutopayUID     string
	PaidAt                  *time.Time
	DuplicateAmount         int64
	Credit                  *Credit
	CreditAckedAt           *time.Time
	DuplicateResolvedAt     *time.Time
	ExpiresAt, CreatedAt    time.Time
	PaidAmount              *int64
	PaidChannel, PaidRef    string
	PaidTxnID, MerchantName string

	checkoutURL string
}

const paymentSelect = `SELECT p.id, p.merchant_id, p.uid, p.request_id, p.account_ref, p.amount, p.currency, p.description, p.return_url, p.channel,
	p.status, p.failure_reason, coalesce(k.uid,''), coalesce(a.uid,''), p.paid_at, p.duplicate_amount, p.credit_amount, p.credit_unit, coalesce(r.uid,''),
	p.credit_acked_at, p.duplicate_resolved_at, p.expires_at, p.created_at, t.paid_amount, coalesce(c.code,''), coalesce(t.ref,''), coalesce(t.provider_txn_id,''), m.name
	FROM payments p JOIN merchants m ON m.id = p.merchant_id LEFT JOIN cards k ON k.id = p.card_id LEFT JOIN autopays a ON a.id = p.autopay_id
	LEFT JOIN credit_rules r ON r.id = p.credit_rule_id LEFT JOIN transactions t ON t.id = p.paid_transaction_id LEFT JOIN channels c ON c.id = t.channel_id `

func (s *Service) scanPayment(row pgx.Row) (p Payment, err error) {
	var c Credit
	err = row.Scan(&p.ID, &p.MerchantID, &p.UID, &p.RequestID, &p.AccountRef, &p.Amount, &p.Currency, &p.Description, &p.ReturnURL, &p.OnlyChannel,
		&p.Status, &p.FailureReason, &p.CardUID, &p.AutopayUID, &p.PaidAt, &p.DuplicateAmount, &c.Amount, &c.Unit, &c.RuleID,
		&p.CreditAckedAt, &p.DuplicateResolvedAt, &p.ExpiresAt, &p.CreatedAt, &p.PaidAmount, &p.PaidChannel, &p.PaidRef, &p.PaidTxnID, &p.MerchantName)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errf(CodeNotFound, "không có thanh toán này")
	}
	if c.Amount > 0 {
		p.Credit = &c
	}
	if p.Status == "pending" && p.CardUID == "" {
		p.checkoutURL = s.publicURL + "/pay/" + p.UID
	}
	return p, err
}

// PaymentView là dạng JSON công khai, dùng chung cho API và webhook gửi đi.
type PaymentView struct {
	ID              string     `json:"id"`
	RequestID       string     `json:"request_id"`
	Status          string     `json:"status"`
	Amount          int64      `json:"amount"`
	Currency        string     `json:"currency"`
	PaidAmount      *int64     `json:"paid_amount"`
	AccountRef      string     `json:"account_ref,omitempty"`
	Description     string     `json:"description"`
	Credit          *Credit    `json:"credit"`
	CreditAckedAt   *time.Time `json:"credit_acked_at,omitempty"`
	CheckoutURL     string     `json:"checkout_url,omitempty"`
	Channel         string     `json:"channel,omitempty"`
	TransactionRef  string     `json:"transaction_ref,omitempty"`
	ProviderTxnID   string     `json:"provider_txn_id,omitempty"`
	DuplicateAmount int64      `json:"duplicate_amount,omitempty"`
	FailureReason   string     `json:"failure_reason,omitempty"`
	CardID          string     `json:"card_id,omitempty"`
	AutopayID       string     `json:"autopay_id,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	PaidAt          *time.Time `json:"paid_at"`
}

func (p Payment) View() PaymentView {
	return PaymentView{p.UID, p.RequestID, p.Status, p.Amount, p.Currency, p.PaidAmount, p.AccountRef, p.Description, p.Credit, p.CreditAckedAt,
		p.checkoutURL, p.PaidChannel, p.PaidRef, p.PaidTxnID, p.DuplicateAmount, p.FailureReason, p.CardUID, p.AutopayUID, p.CreatedAt, p.ExpiresAt, p.PaidAt}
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

	autopayID int64
}

// CreditRequest: để trống cả hai thì tính theo quy tắc; merchant tự tính thì điền cả hai.
type CreditRequest struct {
	Amount int64  `json:"amount"`
	Unit   string `json:"unit"`
}

// checkReturnOrigin chỉ cho khách quay về trang merchant đã khai, để không ai mượn tên
// miền thanh toán dẫn khách sang trang giả. strict=false bỏ qua khi merchant chưa khai gì.
func (s *Service) checkReturnOrigin(ctx context.Context, merchantID int64, raw string, strict bool) error {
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
	if u.User != nil || ((strict || len(allowed) > 0) && !slices.Contains(allowed, origin(u))) {
		return errf(CodeInvalid, "return_url phải thuộc tên miền đã khai trong phần Tích hợp")
	}
	return nil
}

func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

// SetReturnOrigins nhận dạng https://shop.example; http chỉ cho máy đang phát triển.
func (s *Service) SetReturnOrigins(ctx context.Context, by audit.Actor, merchantID int64, raw []string) error {
	out := []string{}
	for _, v := range raw {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
			return errf(CodeInvalid, "%q không hợp lệ: cần dạng https://shop.example, không kèm đường dẫn", v)
		}
		if o := origin(u); !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	if len(out) > 20 {
		return errf(CodeInvalid, "tối đa 20 tên miền")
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
	WalletEnabled bool
	ReturnOrigins []string
}

func (s *Service) Integration(ctx context.Context, merchantID int64) (i Integration, err error) {
	err = s.db.QueryRow(ctx, `SELECT wallet_enabled, return_origins FROM merchants WHERE id=$1`, merchantID).Scan(&i.WalletEnabled, &i.ReturnOrigins)
	return i, err
}

// SetWallet bật chế độ giữ số dư. Mặc định tắt: dịch vụ chỉ làm cầu nối thanh toán.
func (s *Service) SetWallet(ctx context.Context, by audit.Actor, merchantID int64, on bool) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE merchants SET wallet_enabled=$2 WHERE id=$1`, merchantID, on); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.wallet", fmt.Sprint(on), "")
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
	if r.Amount <= 0 || r.Amount > maxAmount {
		return p, false, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return p, false, err
	}
	hash := sha256.Sum256(raw)
	if p, err = s.samePayment(ctx, caller.MerchantID, r.RequestID, hash[:]); !IsCode(err, CodeNotFound) {
		if err == nil && p.Status == "pending" && r.CardID != "" { // lần trước có thể dừng trước khi kịp trừ thẻ
			p, err = s.chargePayment(ctx, p)
		}
		return p, false, err
	}

	ttl := defaultExpiry
	if r.ExpiresIn != 0 {
		if ttl = time.Duration(r.ExpiresIn) * time.Second; r.ExpiresIn < 0 || r.ExpiresIn > int64(maxExpiry/time.Second) || ttl < minExpiry {
			return p, false, errf(CodeInvalid, "expires_in phải từ %d đến %d giây", int(minExpiry.Seconds()), int(maxExpiry.Seconds()))
		}
	}
	if err := s.checkReturnOrigin(ctx, caller.MerchantID, r.ReturnURL, true); err != nil {
		return p, false, err
	}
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
		return tx.QueryRow(ctx, `INSERT INTO payments (merchant_id, api_key_id, uid, request_id, request_hash, account_ref, amount, currency, description,
			return_url, channel, card_id, autopay_id, credit_amount, credit_unit, credit_rule_id, expires_at, created_at)
		VALUES ($1,nullif($2::bigint,0),$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12::bigint,0),nullif($13::bigint,0),$14,$15,nullif($16::bigint,0),$17,$18)
		ON CONFLICT ON CONSTRAINT payments_request_key DO NOTHING RETURNING id`,
			caller.MerchantID, caller.APIKeyID, uid, r.RequestID, hash[:], r.AccountRef, r.Amount, r.Currency, r.Description,
			r.ReturnURL, r.Channel, card.ID, r.autopayID, credit.Amount, credit.Unit, ruleID, now.Add(ttl), now).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) { // yêu cầu cùng request_id vừa thắng
		p, err = s.samePayment(ctx, caller.MerchantID, r.RequestID, hash[:])
		return p, false, err
	}
	if err != nil {
		return p, false, err
	}
	if p, err = s.payment(ctx, `p.id=$1`, id); err == nil && r.CardID != "" {
		p, err = s.chargePayment(ctx, p)
	}
	return p, true, err
}

func (s *Service) samePayment(ctx context.Context, merchantID int64, requestID string, hash []byte) (Payment, error) {
	p, err := s.payment(ctx, `p.merchant_id=$1 AND p.request_id=$2`, merchantID, requestID)
	if err != nil {
		return p, err
	}
	var same bool
	if err := s.db.QueryRow(ctx, `SELECT request_hash = $2 FROM payments WHERE id=$1`, p.ID, hash).Scan(&same); err != nil {
		return p, err
	}
	if !same {
		return Payment{}, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return p, nil
}

func (s *Service) payment(ctx context.Context, where string, args ...any) (Payment, error) {
	return s.scanPayment(s.db.QueryRow(ctx, paymentSelect+`WHERE `+where, args...))
}

func (s *Service) GetPayment(ctx context.Context, merchantID int64, uid string) (Payment, error) {
	return s.payment(ctx, `p.merchant_id=$1 AND p.uid=$2`, merchantID, uid)
}

// payable trả các kênh thu được số tiền này. only khác rỗng thì chỉ xét kênh đó.
func (s *Service) payable(ctx context.Context, merchantID, amount int64, currency, only string) ([]Channel, error) {
	all, err := s.ListChannels(ctx, merchantID, false)
	if err != nil {
		return nil, err
	}
	var out []Channel
	outOfRange := false
	for _, c := range all {
		if (only != "" && c.Code != only) || c.Currency != currency {
			continue
		}
		if _, ok := s.providers[c.Provider]; !ok {
			continue
		}
		if amount < c.MinAmount || amount > c.MaxAmount {
			outOfRange = true
			continue
		}
		out = append(out, c)
	}
	switch {
	case len(out) > 0:
		return out, nil
	case outOfRange:
		return nil, errf(CodeOutOfRange, "số tiền ngoài hạn mức của kênh thanh toán")
	case only != "":
		return nil, errf(CodeDisabled, "kênh %s không có, đang tắt hoặc không nhận %s", only, currency)
	}
	return nil, errf(CodeDisabled, "chưa có kênh nào đang bật nhận %s", currency)
}

// chargePayment trừ thẻ đã lưu, đúng một lần cho mỗi thanh toán: request_id của lần thử cố định.
func (s *Service) chargePayment(ctx context.Context, p Payment) (Payment, error) {
	ctx = context.WithoutCancel(ctx)
	_, _, err := s.createTx(ctx, Caller{MerchantID: p.MerchantID}, TopupRequest{RequestID: attemptPrefix + p.UID + ":1", AccountRef: p.AccountRef,
		Amount: p.Amount, Description: p.Description, CardID: p.CardUID, paymentID: p.ID})
	if pe, ok := errors.AsType[*Error](err); ok { // không tạo được lần thử, ví dụ thẻ vừa bị gỡ
		if err := s.failPayment(ctx, p.ID, pe.Code); err != nil {
			return p, err
		}
	} else if err != nil {
		return p, err
	}
	return s.payment(ctx, `p.id=$1`, p.ID)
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
	return notify.Enqueue(ctx, tx, p.MerchantID, txID, typ, p.View())
}

// attemptChanged cập nhật thanh toán khi một lần thử của nó đổi trạng thái. Chạy trong
// cùng transaction; luôn khoá giao dịch trước, thanh toán sau.
func (s *Service) attemptChanged(ctx context.Context, tx pgx.Tx, t Transaction, to string) error {
	var status string
	var amount, cardID, ruleID, creditAmount int64
	if err := tx.QueryRow(ctx, `SELECT status, amount, coalesce(card_id,0), coalesce(credit_rule_id,0), credit_amount FROM payments WHERE id=$1 FOR UPDATE`, t.paymentID).
		Scan(&status, &amount, &cardID, &ruleID, &creditAmount); err != nil {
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
	case to == "review":
		next = "review"
	case status == "review" && t.FailureReason == reasonRejected:
		next = "failed"
	case cardID != 0 && status == "pending": // khách không tự thử lại được
		next = to
	}
	if next == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE payments SET status=$2, failure_reason=$3 WHERE id=$1`, t.paymentID, next, t.FailureReason); err != nil {
		return err
	}
	if next == "review" { // chưa có kết quả, chờ người duyệt
		return nil
	}
	return s.notifyPayment(ctx, tx, t.paymentID, t.ID, "payment."+next)
}

// ExpirePayments đóng các thanh toán quá hạn mà không còn lần thử nào đang chờ kết quả.
func (s *Service) ExpirePayments(ctx context.Context) (n int, err error) {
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
	Waiting  string // mã lần thử đang chờ cổng xác nhận, rỗng nếu không có
	Failed   bool   // lần thử gần nhất thất bại
}

func (c Checkout) Open() bool { return c.Status == "pending" && time.Now().Before(c.ExpiresAt) }

func (s *Service) Checkout(ctx context.Context, uid string) (c Checkout, err error) {
	if c.Payment, err = s.payment(ctx, `p.uid=$1 AND m.enabled`, uid); err != nil {
		return c, err
	}
	if c.CardUID != "" {
		return c, errf(CodeNotFound, "thanh toán này không cần khách thao tác")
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
	}
	return c, err
}

// StartPayment mở một lần thử qua kênh khách chọn và trả link của cổng. payURL rỗng: không
// còn gì để trả, trang thanh toán sẽ hiện trạng thái mới.
func (s *Service) StartPayment(ctx context.Context, uid, channel, clientIP string) (payURL string, err error) {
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
	t, _, err := s.createTx(ctx, Caller{MerchantID: c.MerchantID}, TopupRequest{RequestID: fmt.Sprintf("%s%s:%d", attemptPrefix, c.UID, len(ts)+1),
		AccountRef: c.AccountRef, Channel: channel, Amount: c.Amount, Description: c.Description, ClientIP: clientIP, paymentID: c.ID})
	if IsCode(err, CodeConflict) || (err == nil && t.PayURL == "") { // hai lần bấm cùng lúc
		return "", errf(CodeProvider, "đang mở trang thanh toán, hãy thử lại sau vài giây")
	}
	return t.PayURL, err
}

type PaymentFilter struct {
	Status, After string
	Search        string // khớp chính xác mã thanh toán, mã yêu cầu hoặc mã khách
	Unacked       bool   // đã trả tiền nhưng merchant chưa báo đã cộng credit
	Duplicate     bool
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
	rows, err := s.db.Query(ctx, paymentSelect+`WHERE p.merchant_id=$1 AND ($2 = '' OR p.status=$2) AND ($3 = '' OR $3 IN (p.uid, p.request_id, p.account_ref))
		AND (NOT $4 OR (p.status='paid' AND p.credit_amount > 0 AND p.credit_acked_at IS NULL)) AND (NOT $5 OR (p.duplicate_amount > 0 AND p.duplicate_resolved_at IS NULL))
		AND ($6::bigint IS NULL OR p.id < $6) ORDER BY p.id DESC LIMIT $7`, merchantID, f.Status, f.Search, f.Unacked, f.Duplicate, before, f.Limit)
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
type Attention struct{ Unacked, Duplicate int }

func (s *Service) PaymentAttention(ctx context.Context, merchantID int64) (a Attention, err error) {
	err = s.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE credit_amount > 0 AND credit_acked_at IS NULL AND paid_at < now() - make_interval(secs => $2)),
		count(*) FILTER (WHERE duplicate_amount > 0 AND duplicate_resolved_at IS NULL) FROM payments WHERE merchant_id=$1 AND status='paid'`, merchantID, AckGrace.Seconds()).Scan(&a.Unacked, &a.Duplicate)
	return a, err
}
