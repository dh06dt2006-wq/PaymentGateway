package payment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Hoàn tiền cho khách qua chính cổng đã thu. Hoàn tiền làm ở nơi khác: xem reversal.go.
//
// Quy tắc giữ tiền: mỗi lần hoàn được gửi sang cổng đúng một lần. Mất phản hồi thì tra lại cổng, không bao giờ
// gửi lại. Khoản chưa rõ kết quả vẫn tính là đã hoàn khi xét số còn hoàn được.

const (
	refundBatch = 20
	// refundLost: cổng vẫn báo không có lần hoàn này sau chừng ấy thời gian thì yêu cầu đã không tới nơi.
	refundLost = 30 * time.Minute
	// refundManual: sớm hơn mức này thì chưa cho người quản trị tự kết luận, vì cổng có thể đang trả lời.
	refundManual = 15 * time.Minute
	// refundStale: lâu hơn mức này thì nhắc người quản trị xem trên trang của cổng.
	refundStale = 24 * time.Hour
)

// GatewayRefund là một lần hoàn tiền qua cổng, cũng là dạng JSON của API và webhook.
type GatewayRefund struct {
	ID               string     `json:"id"`
	RequestID        string     `json:"request_id"`
	PaymentID        string     `json:"payment_id"`
	PaymentRequestID string     `json:"payment_request_id"`
	TransactionRef   string     `json:"transaction_ref"`
	Status           string     `json:"status"` // pending, succeeded, failed
	Amount           int64      `json:"amount"`
	Currency         string     `json:"currency"`
	Reason           string     `json:"reason"`
	FailureReason    string     `json:"failure_reason,omitempty"`
	ProviderRefundID string     `json:"provider_refund_id,omitempty"`
	Origin           string     `json:"origin"`                  // app; gateway: làm trên trang của cổng; manual: người quản trị ghi lại
	CreditChange     int64      `json:"credit_change,omitempty"` // âm: phải thu lại từng ấy credit của khách; dương: trả lại
	CreatedAt        time.Time  `json:"created_at"`
	FinishedAt       *time.Time `json:"finished_at"`

	CreatedBy string     `json:"-"`
	Note      string     `json:"-"`
	SentAt    *time.Time `json:"-"`

	id, merchantID, transactionID, channelID int64
	paymentID                                int64
	paid                                     int64
	providerTxnID                            string
	txCreatedAt                              time.Time
	connectionID                             int64
}

// CanClose: cổng không cho biết kết quả đủ lâu thì người quản trị xem trên trang của cổng rồi tự kết luận.
func (f GatewayRefund) CanClose() bool {
	since := f.CreatedAt // chưa gửi được, ví dụ không mở được khoá của kênh
	if f.SentAt != nil {
		since = *f.SentAt
	}
	return f.Status == "pending" && f.Origin == "app" && time.Since(since) >= refundManual
}

type GatewayRefundRequest struct {
	RequestID      string `json:"request_id"`
	Amount         int64  `json:"amount"`
	Reason         string `json:"reason"`
	TransactionRef string `json:"transaction_ref"` // rỗng: lần trả đã được nhận; khác rỗng để hoàn khoản khách trả trùng
}

const refundSelect = `SELECT f.ref, f.request_id, p.uid, p.request_id, t.ref, f.status, f.amount, f.currency, f.reason, f.failure_reason, f.provider_refund_id,
	f.created_at, f.finished_at, f.created_by, f.note, f.sent_at, f.origin, f.credit_change, f.id, f.merchant_id, f.payment_id, t.id, t.channel_id, t.paid_amount, t.provider_txn_id, t.created_at, coalesce(p.connection_id,0)
	FROM refunds f JOIN payments p ON p.id = f.payment_id JOIN transactions t ON t.id = f.transaction_id `

func scanRefund(row pgx.Row) (f GatewayRefund, err error) {
	err = row.Scan(&f.ID, &f.RequestID, &f.PaymentID, &f.PaymentRequestID, &f.TransactionRef, &f.Status, &f.Amount, &f.Currency, &f.Reason, &f.FailureReason, &f.ProviderRefundID,
		&f.CreatedAt, &f.FinishedAt, &f.CreatedBy, &f.Note, &f.SentAt, &f.Origin, &f.CreditChange, &f.id, &f.merchantID, &f.paymentID, &f.transactionID, &f.channelID, &f.paid, &f.providerTxnID, &f.txCreatedAt, &f.connectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errf(CodeNotFound, "không có lần hoàn này")
	}
	return f, err
}

func (s *Service) refunds(ctx context.Context, where string, args ...any) ([]GatewayRefund, error) {
	rows, err := s.db.Query(ctx, refundSelect+where+` ORDER BY f.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GatewayRefund, error) { return scanRefund(r) })
}

func (s *Service) ListRefunds(ctx context.Context, merchantID int64, paymentUID string) ([]GatewayRefund, error) {
	p, err := s.payment(ctx, `p.merchant_id=$1 AND p.uid=$2`, merchantID, paymentUID)
	if err != nil {
		return nil, err
	}
	return s.refunds(ctx, `WHERE f.payment_id=$1`, p.ID)
}

// Refundable cho biết một giao dịch còn bao nhiêu chưa hoàn; Blocked khác rỗng là lý do không hoàn qua cổng được.
// CanRecord: vẫn ghi lại được lần hoàn đã làm ở nơi khác.
type Refundable struct {
	Remaining int64
	Blocked   string
	CanRecord bool
	Refunds   []GatewayRefund
}

func (s *Service) Refundable(ctx context.Context, t Transaction) (r Refundable, err error) {
	if r.Refunds, err = s.refunds(ctx, `WHERE f.transaction_id=$1`, t.ID); err != nil {
		return r, err
	}
	left, blocked, err := s.refundable(ctx, s.db, t.ID)
	r.Remaining, r.CanRecord = left, left > 0
	if blocked != nil {
		r.Blocked, r.CanRecord = blocked.reason, left > 0 && blocked.outside
	}
	return r, err
}

// block là lý do không hoàn qua cổng được. outside: tiền vẫn có thể đã được hoàn ở nơi khác và ghi lại.
type block struct {
	reason  string
	outside bool
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// refundable trả số tiền chưa hoàn. Khi tạo lần hoàn, người gọi phải đang giữ khoá dòng giao dịch.
func (s *Service) refundable(ctx context.Context, q querier, txID int64) (int64, *block, error) {
	var status, reason, currency, paidCurrency, provider string
	var paid, used, paymentID int64
	var closed, disputed bool
	if err := q.QueryRow(ctx, `SELECT t.status, t.failure_reason, t.currency, t.paid_currency, coalesce(t.paid_amount,0), coalesce(t.payment_id,0), c.provider,
		(SELECT coalesce(sum(amount),0)::bigint FROM refunds WHERE transaction_id=t.id AND status <> 'failed') + `+lostAmount+`,
		EXISTS (SELECT 1 FROM disputes WHERE transaction_id=t.id AND status='open'),
		coalesce(p.duplicate_resolved_at IS NOT NULL AND t.status='paid' AND p.paid_transaction_id IS DISTINCT FROM t.id, false)
		FROM transactions t JOIN channels c ON c.id=t.channel_id LEFT JOIN payments p ON p.id=t.payment_id WHERE t.id=$1`, txID).
		Scan(&status, &reason, &currency, &paidCurrency, &paid, &paymentID, &provider, &used, &disputed, &closed); err != nil {
		return 0, nil, err
	}
	left := max(paid-used, 0)
	switch {
	case paymentID == 0:
		return 0, &block{"khoản nạp số dư của bản cũ không hoàn ở đây được", false}, nil
	case (status != "paid" && reason != reasonRejected) || paid <= 0:
		return 0, &block{"chưa thu được tiền nên không có gì để hoàn", false}, nil
	case paidCurrency != currency:
		return 0, &block{"cổng báo sai tiền tệ, hãy hoàn trên trang của cổng", false}, nil
	case closed && used < paid:
		return 0, &block{"khoản trả trùng này đã được ghi nhận là hoàn rồi", false}, nil
	case disputed: // ngân hàng đang giữ tiền: hoàn nữa là mất hai lần
		return left, &block{"khách đang khiếu nại khoản này với ngân hàng, hãy chờ kết quả", true}, nil
	}
	p, ok := s.providers[provider]
	if !ok {
		return 0, nil, fmt.Errorf("cổng %q chưa được đăng ký", provider)
	}
	if _, ok := p.(gateway.Refunder); !ok {
		return left, &block{p.Info().Name + " không có API hoàn tiền, hãy hoàn trên trang của cổng rồi ghi lại ở đây", true}, nil
	}
	return left, nil, nil
}

// CreateRefund hoàn tiền theo yêu cầu của hệ thống tích hợp. Cùng request_id chỉ hoàn một lần.
func (s *Service) CreateRefund(ctx context.Context, c Caller, paymentUID string, r GatewayRefundRequest) (GatewayRefund, bool, error) {
	return s.createRefund(ctx, c, audit.Actor{}, paymentUID, r)
}

// AdminCreateRefund hoàn từ trang quản trị: bắt buộc có lý do và ghi nhật ký.
func (s *Service) AdminCreateRefund(ctx context.Context, by audit.Actor, merchantID int64, paymentUID string, r GatewayRefundRequest) (GatewayRefund, error) {
	if strings.TrimSpace(r.Reason) == "" {
		return GatewayRefund{}, errf(CodeInvalid, "cần ghi lý do hoàn")
	}
	f, _, err := s.createRefund(ctx, Caller{MerchantID: merchantID}, by, paymentUID, r)
	return f, err
}

func (s *Service) createRefund(ctx context.Context, c Caller, by audit.Actor, paymentUID string, r GatewayRefundRequest) (f GatewayRefund, created bool, err error) {
	r.Reason = strings.TrimSpace(r.Reason)
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("reason", r.Reason, 200, false)); err != nil {
		return f, false, errf(CodeInvalid, "%s", err.Error())
	}
	if r.Amount <= 0 || r.Amount > maxAmount {
		return f, false, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	if strings.HasPrefix(r.RequestID, outsidePrefix) {
		return f, false, errf(CodeInvalid, "request_id không được bắt đầu bằng %q", outsidePrefix)
	}
	now := s.CanCallProviders()
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Khoá giao dịch để các yêu cầu hoàn đồng thời xếp hàng.
		var txID, paymentID int64
		var currency string
		err := tx.QueryRow(ctx, `SELECT t.id, p.id, t.currency FROM payments p JOIN transactions t ON t.payment_id=p.id
			WHERE p.merchant_id=$1 AND p.uid=$2 AND CASE WHEN $3='' THEN t.id=p.paid_transaction_id ELSE t.ref=$3 END FOR UPDATE OF t`, c.MerchantID, paymentUID, r.TransactionRef).
			Scan(&txID, &paymentID, &currency)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := s.scanPayment(tx.QueryRow(ctx, paymentSelect+`WHERE p.merchant_id=$1 AND p.uid=$2`, c.MerchantID, paymentUID)); err != nil {
				return err
			}
			if r.TransactionRef != "" {
				return errf(CodeNotFound, "thanh toán này không có giao dịch %s", r.TransactionRef)
			}
			return errf(CodeNotRefundable, "chưa thu được tiền nên không có gì để hoàn")
		}
		if err != nil {
			return err
		}
		f, err = scanRefund(tx.QueryRow(ctx, refundSelect+`WHERE f.merchant_id=$1 AND f.request_id=$2`, c.MerchantID, r.RequestID))
		if err == nil {
			if f.transactionID != txID || f.Amount != r.Amount {
				return errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
			}
			return nil
		}
		if !IsCode(err, CodeNotFound) {
			return err
		}
		left, blocked, err := s.refundable(ctx, tx, txID)
		if err != nil {
			return err
		}
		if blocked != nil {
			return errf(CodeNotRefundable, "%s", blocked.reason)
		}
		if r.Amount > left {
			return errf(CodeRefundOverPaid, "chỉ còn hoàn được %d %s cho khoản này", left, currency)
		}
		if err := refundLimit(ctx, tx, c, currency, r.Amount); err != nil {
			return err
		}
		who, wait := "api", 0
		if by.Name != "" {
			who = by.Name
		}
		if now { // sắp gửi ngay bên dưới; tiến trình nền chỉ làm thay nếu bước đó không chạy được
			wait = 60
		}
		ref := newRef(time.Now())
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (merchant_id, payment_id, transaction_id, api_key_id, ref, request_id, amount, currency, reason, created_by, next_check_at)
			VALUES ($1,$2,$3,nullif($4::bigint,0),$5,$6,$7,$8,$9,$10, now() + make_interval(secs => $11))`,
			c.MerchantID, paymentID, txID, c.APIKeyID, ref, r.RequestID, r.Amount, currency, r.Reason, who, wait); err != nil {
			return err
		}
		created = true
		if by.Name != "" {
			if err := audit.Write(ctx, tx, by, c.MerchantID, "payment.refund", paymentUID, fmt.Sprintf("hoàn %d %s qua cổng, mã %s; %s", r.Amount, currency, ref, r.Reason)); err != nil {
				return err
			}
		}
		f, err = scanRefund(tx.QueryRow(ctx, refundSelect+`WHERE f.ref=$1`, ref))
		return err
	})
	if err != nil {
		return GatewayRefund{}, false, err
	}
	if created && now {
		// Người gọi bỏ đi giữa chừng cũng không được làm mất câu trả lời của cổng.
		ctx := context.WithoutCancel(ctx)
		if err := s.sendRefund(ctx, f.id); err != nil {
			s.log.Error("gửi hoàn tiền lỗi, tiến trình nền sẽ làm tiếp", "refund", f.ID, "err", err)
		}
		f, err = scanRefund(s.db.QueryRow(ctx, refundSelect+`WHERE f.id=$1`, f.id))
	}
	return f, created, err
}

// refundLimit chặn key hoàn quá hạn mức trong ngày. Khoá dòng key để các yêu cầu cùng lúc xếp hàng.
func refundLimit(ctx context.Context, tx pgx.Tx, c Caller, currency string, amount int64) error {
	if c.APIKeyID == 0 {
		return nil
	}
	var limits map[string]int64
	if err := tx.QueryRow(ctx, `SELECT refund_limits FROM api_keys WHERE id=$1 FOR NO KEY UPDATE`, c.APIKeyID).Scan(&limits); err != nil {
		return err
	}
	y, m, d := time.Now().In(vnTime).Date()
	var used int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount),0)::bigint FROM refunds WHERE api_key_id=$1 AND created_at >= $2 AND currency=$3 AND status <> 'failed'`,
		c.APIKeyID, time.Date(y, m, d, 0, 0, 0, 0, vnTime), currency).Scan(&used); err != nil {
		return err
	}
	if limit := limits[currency]; amount > limit-used {
		return errf(CodeKeyLimit, "API key này chỉ được hoàn %d %s mỗi ngày, hôm nay đã dùng %d", limit, currency, used)
	}
	return nil
}

func (s *Service) refunder(ctx context.Context, f GatewayRefund) (gateway.Refunder, gateway.Config, gateway.RefundRequest, error) {
	var req gateway.RefundRequest
	ch, err := s.channel(ctx, `id=$1`, f.channelID)
	if err != nil {
		return nil, gateway.Config{}, req, err
	}
	p, cfg, err := s.open(ctx, ch)
	if err != nil {
		return nil, cfg, req, err
	}
	rf, ok := p.(gateway.Refunder)
	if !ok {
		return nil, cfg, req, fmt.Errorf("cổng %s không hoàn tiền được", ch.Provider)
	}
	req = gateway.RefundRequest{Ref: f.ID, PaymentRef: f.TransactionRef, ProviderTxnID: f.providerTxnID, Amount: f.Amount, Paid: f.paid, Currency: f.Currency,
		PaymentCreatedAt: f.txCreatedAt, CreatedAt: f.CreatedAt, ProviderRefundID: f.ProviderRefundID}
	err = s.db.QueryRow(ctx, `SELECT coalesce(sum(amount),0)::bigint FROM refunds WHERE transaction_id=$1 AND id <> $2 AND status <> 'failed'`, f.transactionID, f.id).Scan(&req.RefundedBefore)
	return rf, cfg, req, err
}

// sendRefund gửi một lần hoàn sang cổng. sent_at được ghi TRƯỚC khi gọi: tiến trình chết giữa chừng thì lần sau chỉ tra lại.
func (s *Service) sendRefund(ctx context.Context, id int64) error {
	f, err := scanRefund(s.db.QueryRow(ctx, refundSelect+`WHERE f.id=$1`, id))
	if err != nil {
		return err
	}
	rf, cfg, req, err := s.refunder(ctx, f) // lỗi ở đây là chưa gửi gì
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `UPDATE refunds SET sent_at=now(), next_check_at=now() + interval '1 minute' WHERE id=$1 AND sent_at IS NULL AND status='pending'`, id)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, providerTimeout)
	res, perr := rf.Refund(pctx, cfg, req)
	cancel()
	if r, ok := errors.AsType[*gateway.Rejection](perr); ok {
		s.log.Warn("cổng từ chối hoàn tiền", "refund", f.ID, "err", perr)
		return s.finishRefund(ctx, f, "failed", "provider:"+r.Code, "", clip(r.Error()))
	}
	return s.applyRefund(ctx, f, res, perr)
}

func (s *Service) checkRefund(ctx context.Context, f GatewayRefund) error {
	rf, cfg, req, err := s.refunder(ctx, f)
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	res, perr := rf.QueryRefund(pctx, cfg, req)
	return s.applyRefund(ctx, f, res, perr)
}

// applyRefund: chỉ câu trả lời rõ ràng mới kết thúc lần hoàn, còn lại để chờ và tra tiếp.
func (s *Service) applyRefund(ctx context.Context, f GatewayRefund, res gateway.RefundResult, perr error) error {
	note := ""
	switch {
	case perr != nil:
		s.log.Warn("chưa rõ kết quả hoàn tiền", "refund", f.ID, "err", perr)
		note = clip(perr.Error())
	case res.Status == gateway.StatusPaid:
		return s.finishRefund(ctx, f, "succeeded", "", res.ProviderRefundID, "")
	case res.Status == gateway.StatusFailed:
		return s.finishRefund(ctx, f, "failed", "provider:"+res.RawCode, res.ProviderRefundID, "")
	case res.Status == gateway.StatusNotFound:
		if f.SentAt != nil && time.Since(*f.SentAt) >= refundLost && f.ProviderRefundID == "" {
			return s.finishRefund(ctx, f, "failed", "not_received", "", "cổng không nhận được yêu cầu này")
		}
		note = "cổng chưa thấy yêu cầu này"
	case res.Status == gateway.StatusPending:
		note = "cổng đang xử lý"
	default:
		return fmt.Errorf("trạng thái hoàn tiền lạ: %q", res.Status)
	}
	_, err := s.db.Exec(ctx, `UPDATE refunds SET note=$2, provider_refund_id=CASE WHEN $3 = '' THEN provider_refund_id ELSE $3 END,
		next_check_at=now() + CASE WHEN created_at > now() - interval '1 hour' THEN interval '1 minute' WHEN created_at > now() - interval '1 day' THEN interval '15 minutes' ELSE interval '6 hours' END
		WHERE id=$1 AND status='pending'`, f.id, note, res.ProviderRefundID)
	return err
}

func clip(s string) string {
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300])
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "?")
}

func (s *Service) finishRefund(ctx context.Context, f GatewayRefund, status, reason, providerID, note string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := s.finishRefundTx(ctx, tx, f, status, reason, providerID, note)
		return err
	})
}

// finishRefundTx là nơi duy nhất đổi kết quả một lần hoàn. Trả false nếu không có gì thay đổi. Kết quả đã chốt chỉ đổi
// trong hai trường hợp: ngân hàng trả lại tiền đã hoàn, và cổng cho thấy đã hoàn dù trước đó kết luận là không.
func (s *Service) finishRefundTx(ctx context.Context, tx pgx.Tx, f GatewayRefund, status, reason, providerID, note string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE refunds SET status=$2, failure_reason=$3, provider_refund_id=CASE WHEN $4 = '' THEN provider_refund_id ELSE $4 END,
		note=$5, finished_at=now() WHERE id=$1 AND (status='pending' OR (status='succeeded' AND $2='failed' AND origin <> 'manual')
		OR (status='failed' AND $2='succeeded' AND failure_reason IN ('not_received','closed_by_admin')))`, f.id, status, reason, providerID, note)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if status == "succeeded" { // khoản trả trùng đã hoàn hết thì không còn gì phải nhắc
		if _, err := tx.Exec(ctx, `UPDATE payments p SET duplicate_resolved_at=now() WHERE p.id=(SELECT payment_id FROM refunds WHERE id=$1)
			AND p.duplicate_amount > 0 AND p.duplicate_resolved_at IS NULL AND p.duplicate_amount <= (SELECT coalesce(sum(f.amount),0) FROM refunds f
			JOIN transactions t ON t.id=f.transaction_id WHERE f.payment_id=p.id AND f.status='succeeded' AND t.status='paid' AND t.id IS DISTINCT FROM p.paid_transaction_id)`, f.id); err != nil {
			return false, err
		}
	} else if f.Status == "succeeded" { // tiền quay về merchant: khoản trả trùng lại phải nhắc
		if _, err := tx.Exec(ctx, `UPDATE payments p SET duplicate_resolved_at=NULL FROM refunds f WHERE f.id=$1 AND p.id=f.payment_id AND p.duplicate_amount > 0 AND f.transaction_id IS DISTINCT FROM p.paid_transaction_id`, f.id); err != nil {
			return false, err
		}
	}
	change, err := returnCredit(ctx, tx, f.paymentID)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE refunds SET credit_change=$2 WHERE id=$1`, f.id, change); err != nil {
		return false, err
	}
	if f, err = scanRefund(tx.QueryRow(ctx, refundSelect+`WHERE f.id=$1`, f.id)); err != nil {
		return false, err
	}
	return true, notify.Enqueue(ctx, tx, f.merchantID, f.connectionID, f.transactionID, "refund."+status, f)
}

// CloseRefund: người quản trị đã xem trên trang của cổng và kết luận thay cho API.
func (s *Service) CloseRefund(ctx context.Context, by audit.Actor, merchantID int64, ref string, succeeded bool, note string) (GatewayRefund, error) {
	if note = strings.TrimSpace(note); note == "" || len(note) > 1000 {
		return GatewayRefund{}, errf(CodeInvalid, "cần ghi lý do (tối đa 1000 ký tự)")
	}
	f, err := scanRefund(s.db.QueryRow(ctx, refundSelect+`WHERE f.merchant_id=$1 AND f.ref=$2`, merchantID, ref))
	if err != nil {
		return f, err
	}
	if !f.CanClose() {
		return f, errf(CodeInvalid, "lần hoàn này đã có kết quả hoặc cổng còn đang trả lời, hãy chờ thêm")
	}
	return f, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		status, reason := "succeeded", ""
		if !succeeded {
			status, reason = "failed", "closed_by_admin"
		}
		ok, err := s.finishRefundTx(ctx, tx, f, status, reason, "", note)
		if err != nil {
			return err
		}
		if !ok {
			return errf(CodeInvalid, "lần hoàn này vừa có kết quả từ cổng")
		}
		return audit.Write(ctx, tx, by, merchantID, "payment.refund_closed", f.PaymentID, fmt.Sprintf("mã %s: %s; %s", ref, map[bool]string{true: "đã hoàn", false: "không hoàn"}[succeeded], note))
	})
}

// RunRefunds gửi các lần hoàn đang xếp hàng và tra các lần chưa rõ kết quả.
func (s *Service) RunRefunds(ctx context.Context) (int, error) {
	// Lùi next_check_at ngay lúc nhận việc để các bản chạy song song không trùng nhau.
	rows, err := s.db.Query(store.System(ctx), `UPDATE refunds SET next_check_at=now() + interval '2 minutes' WHERE id IN (
		SELECT id FROM refunds WHERE status='pending' AND next_check_at <= now() ORDER BY next_check_at LIMIT $1 FOR UPDATE SKIP LOCKED) RETURNING merchant_id, id`, refundBatch)
	if err != nil {
		return 0, err
	}
	todo, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if err != nil {
		return 0, err
	}
	for _, j := range todo {
		if ctx.Err() != nil {
			return len(todo), ctx.Err()
		}
		ctx := store.Merchant(ctx, j.MerchantID)
		f, err := scanRefund(s.db.QueryRow(ctx, refundSelect+`WHERE f.id=$1`, j.ID))
		if err == nil && f.Origin != "app" {
			err = s.recheckOutside(ctx, f)
		} else if err == nil && f.SentAt == nil {
			err = s.sendRefund(ctx, j.ID)
		} else if err == nil {
			err = s.checkRefund(ctx, f)
		}
		if err != nil {
			s.log.Error("hoàn tiền lỗi, sẽ làm lại", "refund", f.ID, "err", err)
		}
	}
	return len(todo), nil
}
