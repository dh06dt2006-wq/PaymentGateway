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
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Tiền bị trả lại sau khi đã thu: hoàn tiền làm trên trang của cổng, hoàn tiền bị ngân hàng trả về, và khiếu nại của
// chủ thẻ. Webhook của cổng chỉ báo có thay đổi, dữ liệu luôn hỏi lại cổng, nên tin tới sai thứ tự hay lặp đều không sao.

// outsidePrefix dành riêng cho request_id của các lần hoàn không do hệ thống này gửi.
const outsidePrefix = "outside:"

var gatewayActor = audit.Actor{Name: "cổng thanh toán"}

// Dispute là một khiếu nại của chủ thẻ với ngân hàng, cũng là dạng JSON của API và webhook.
type Dispute struct {
	ID             string     `json:"id"` // mã phía cổng
	TransactionRef string     `json:"transaction_ref"`
	Status         string     `json:"status"` // inquiry, open, won, lost, closed
	Amount         int64      `json:"amount"`
	Currency       string     `json:"currency"`
	Reason         string     `json:"reason"`
	RespondBy      *time.Time `json:"respond_by"`
	CreditChange   int64      `json:"credit_change,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// lostAmount là số tiền mất hẳn vì thua khiếu nại. Khác tiền tệ thì không quy đổi được, coi như mất cả khoản.
const lostAmount = `(SELECT coalesce(sum(CASE WHEN d.currency=t.currency THEN d.amount ELSE t.paid_amount END),0)::bigint FROM disputes d WHERE d.transaction_id=t.id AND d.status='lost')`

// returnCredit tính lại số credit khách còn được giữ sau khi tiền bị trả lại, theo đúng quy tắc đã khoá lúc tạo thanh
// toán. Trả phần thay đổi: âm là phải thu lại thêm của khách, dương là trả lại cho khách.
func returnCredit(ctx context.Context, tx pgx.Tx, paymentID int64) (int64, error) {
	var credit, returned, ruleID, paid, back int64
	// Khoá dòng thanh toán trước khi cộng, để hai lần hoàn cùng lúc đều được tính.
	if err := tx.QueryRow(ctx, `SELECT credit_amount, credit_returned, coalesce(credit_rule_id,0) FROM payments WHERE id=$1 FOR UPDATE`, paymentID).Scan(&credit, &returned, &ruleID); err != nil || credit == 0 {
		return 0, err
	}
	err := tx.QueryRow(ctx, `SELECT t.paid_amount, (SELECT coalesce(sum(f.amount),0)::bigint FROM refunds f WHERE f.transaction_id=t.id AND f.status='succeeded') + `+lostAmount+`
		FROM payments p JOIN transactions t ON t.id=p.paid_transaction_id WHERE p.id=$1`, paymentID).Scan(&paid, &back)
	if errors.Is(err, pgx.ErrNoRows) { // chưa trả tiền nên chưa có credit nào để thu
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	left := max(paid-back, 0)
	keep := mulDiv(credit, left, paid)
	if back > 0 && left > 0 && ruleID != 0 {
		r, err := scanCreditRule(tx.QueryRow(ctx, creditRuleSelect+`WHERE id=$1`, ruleID))
		if err != nil {
			return 0, err
		}
		// Chỉ bán theo gói thì số tiền còn lại thường không khớp gói nào: chia theo tỉ lệ.
		if n, err := r.Compute(left); err == nil && n > 0 {
			keep = min(n, credit)
		}
	}
	change := returned - (credit - keep)
	if change == 0 {
		return 0, nil
	}
	_, err = tx.Exec(ctx, `UPDATE payments SET credit_returned=$2 WHERE id=$1`, paymentID, credit-keep)
	return change, err
}

// SyncReversals hỏi cổng mọi lần trả tiền lại và khiếu nại của một khoản đã thu rồi ghi vào hệ thống. Trả số thay đổi;
// ok=false nghĩa là cổng này không cho hỏi.
func (s *Service) SyncReversals(ctx context.Context, t Transaction) (changed int, ok bool, err error) {
	ch, err := s.channel(ctx, `id=$1`, t.ChannelID)
	if err != nil {
		return 0, false, err
	}
	p, cfg, err := s.open(ctx, ch)
	if err != nil {
		return 0, false, err
	}
	rr, ok := p.(gateway.ReversalReader)
	if !ok || t.paymentID == 0 || t.PaidAmount == nil {
		return 0, false, nil
	}
	asked := time.Now()
	pctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	// Có lỗi vẫn ghi phần đã đọc được: thiếu quyền đọc khiếu nại không được làm mất tin hoàn tiền.
	v, perr := rr.Reversals(pctx, cfg, gateway.ReversalRequest{Ref: t.Ref, ProviderTxnID: t.ProviderTxnID, Currency: t.PaidCurrency})
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		changed = 0
		if _, err := tx.Exec(ctx, `SELECT 1 FROM transactions WHERE id=$1 FOR UPDATE`, t.ID); err != nil {
			return err
		}
		for _, f := range v.Refunds {
			n, err := s.seeRefund(ctx, tx, t, f)
			if err != nil {
				return err
			}
			changed += n
		}
		for _, d := range v.Disputes {
			n, err := s.seeDispute(ctx, tx, t, d, asked)
			if err != nil {
				return err
			}
			changed += n
		}
		return nil
	})
	return changed, true, errors.Join(perr, err)
}

func (s *Service) seeRefund(ctx context.Context, tx pgx.Tx, t Transaction, f gateway.SeenRefund) (int, error) {
	status := map[gateway.Status]string{gateway.StatusPaid: "succeeded", gateway.StatusFailed: "failed", gateway.StatusPending: "pending"}[f.Status]
	if status == "" {
		return 0, fmt.Errorf("trạng thái hoàn tiền lạ: %q", f.Status)
	}
	reason := ""
	if status == "failed" {
		reason = "provider:" + f.RawCode
	}
	have, err := scanRefund(tx.QueryRow(ctx, refundSelect+`WHERE f.transaction_id=$1 AND (f.ref=$2 OR (f.provider_refund_id=$3 AND $3 <> '')
		OR ($4 AND f.amount=$5 AND f.status <> 'failed' AND f.provider_refund_id='')) ORDER BY f.ref=$2 DESC, f.provider_refund_id=$3 DESC LIMIT 1`, t.ID, f.Ref, f.ID, f.Whole, f.Amount))
	switch {
	case err == nil && status == "pending":
		return 0, nil
	case err == nil:
		moved, err := s.finishRefundTx(ctx, tx, have, status, reason, f.ID, have.Note)
		return boolInt(moved), err
	case !IsCode(err, CodeNotFound):
		return 0, err
	case status == "failed": // làm ở nơi khác và không thành: chưa từng ảnh hưởng tới khoản này
		return 0, nil
	}
	have, err = insertOutside(ctx, tx, t, "gateway", fmt.Sprintf("%s%d:%s", outsidePrefix, t.ChannelID, f.ID), f.Amount, "", gatewayActor.Name, f.ID)
	if err != nil {
		return 0, err
	}
	if err := audit.Write(ctx, tx, gatewayActor, t.MerchantID, "refund.outside", t.PaymentUID, fmt.Sprintf("cổng báo đã hoàn %s, mã %s", FormatMoney(f.Amount, t.Currency), f.ID)); err != nil {
		return 0, err
	}
	if status == "succeeded" {
		_, err = s.finishRefundTx(ctx, tx, have, status, "", f.ID, "")
	}
	return 1, err
}

// insertOutside ghi một lần hoàn đã xảy ra ở nơi khác. sent_at được đặt ngay để không bao giờ bị gửi sang cổng.
func insertOutside(ctx context.Context, tx pgx.Tx, t Transaction, origin, requestID string, amount int64, reason, by, providerID string) (GatewayRefund, error) {
	ref := newRef(time.Now())
	if _, err := tx.Exec(ctx, `INSERT INTO refunds (merchant_id, payment_id, transaction_id, ref, request_id, amount, currency, reason, created_by, origin, provider_refund_id, sent_at, next_check_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now(),now() + interval '15 minutes')`, t.MerchantID, t.paymentID, t.ID, ref, requestID, amount, t.Currency, reason, by, origin, providerID); err != nil {
		return GatewayRefund{}, err
	}
	return scanRefund(tx.QueryRow(ctx, refundSelect+`WHERE f.ref=$1`, ref))
}

var disputeNews = map[string]string{"inquiry": "Ngân hàng hỏi về một khoản thanh toán", "open": "Khách khiếu nại một khoản thanh toán", "won": "Khiếu nại kết thúc, bạn giữ được tiền",
	"lost": "Khiếu nại kết thúc, tiền đã trả lại cho khách", "closed": "Khiếu nại đã khép lại"}

func (s *Service) seeDispute(ctx context.Context, tx pgx.Tx, t Transaction, d gateway.Dispute, asked time.Time) (int, error) {
	title, ok := disputeNews[string(d.Status)]
	if !ok {
		return 0, fmt.Errorf("trạng thái khiếu nại lạ: %q", d.Status)
	}
	var due *time.Time
	if !d.RespondBy.IsZero() {
		due = &d.RespondBy
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO disputes AS o (merchant_id, payment_id, transaction_id, provider_dispute_id, status, amount, currency, reason, respond_by, seen_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT ON CONSTRAINT disputes_provider_key DO UPDATE SET status=$5, amount=$6, currency=$7, reason=$8, respond_by=$9, seen_at=$10, updated_at=now()
		WHERE o.seen_at < $10 AND (o.status, o.amount, o.respond_by) IS DISTINCT FROM ($5, $6, $9) RETURNING id`,
		t.MerchantID, t.paymentID, t.ID, d.ID, string(d.Status), d.Amount, d.Currency, clip(d.Reason), due, asked).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) { // không có gì mới
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	change, err := returnCredit(ctx, tx, t.paymentID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE disputes SET credit_change=$2 WHERE id=$1`, id, change); err != nil {
		return 0, err
	}
	detail := fmt.Sprintf("%s, %s, mã %s", title, FormatMoney(d.Amount, d.Currency), d.ID)
	if due != nil && (d.Status == gateway.DisputeOpen || d.Status == gateway.DisputeInquiry) {
		detail += ". Trả lời trên trang của cổng trước " + due.In(vnTime).Format("15:04 02/01/2006")
	}
	if err := audit.Write(ctx, tx, gatewayActor, t.MerchantID, "payment.disputed", t.PaymentUID, detail); err != nil {
		return 0, err
	}
	return 1, s.notifyPayment(ctx, tx, t.paymentID, t.ID, "payment.disputed")
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// reversalHook xử lý webhook báo một khoản đã thu vừa bị trả lại hoặc khiếu nại.
func (s *Service) reversalHook(ctx context.Context, channelID int64, txnID string) (ref string, out gateway.Outcome, err error) {
	t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.channel_id=$1 AND t.provider_txn_id=$2 ORDER BY t.id LIMIT 1`, channelID, txnID))
	if IsCode(err, CodeNotFound) { // tài khoản ở cổng có thể dùng chung với hệ thống khác
		return "", gateway.OutcomeNotFound, nil
	}
	if err != nil {
		return "", gateway.OutcomeError, err
	}
	n, ok, err := s.SyncReversals(ctx, t)
	switch {
	case err != nil:
		return t.Ref, gateway.OutcomeError, err
	case !ok:
		return t.Ref, gateway.OutcomeIgnored, nil
	case n == 0:
		return t.Ref, gateway.OutcomeDuplicate, nil
	}
	return t.Ref, gateway.OutcomeOK, nil
}

// RecordRefund ghi lại một lần hoàn mà người quản trị đã làm ở nơi khác: trên trang của cổng, hoặc chuyển khoản tay.
// Không gửi gì sang cổng.
func (s *Service) RecordRefund(ctx context.Context, by audit.Actor, merchantID int64, ref, requestID string, amount int64, note string) error {
	note = strings.TrimSpace(note)
	if err := errors.Join(checkText("request_id", requestID, 60, true), checkText("ghi chú", note, 200, true)); err != nil {
		return errf(CodeInvalid, "%s", err.Error())
	}
	t, err := s.GetTransaction(ctx, merchantID, ref)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM transactions WHERE id=$1 FOR UPDATE`, t.ID); err != nil {
			return err
		}
		var again bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refunds WHERE merchant_id=$1 AND request_id=$2)`, merchantID, outsidePrefix+requestID).Scan(&again); err != nil || again {
			return err // bấm hai lần
		}
		left, blocked, err := s.refundable(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		if blocked != nil && !blocked.outside {
			return errf(CodeNotRefundable, "%s", blocked.reason)
		}
		if amount <= 0 || amount > left {
			return errf(CodeRefundOverPaid, "số tiền phải lớn hơn 0 và không quá %s", FormatMoney(left, t.Currency))
		}
		f, err := insertOutside(ctx, tx, t, "manual", outsidePrefix+requestID, amount, note, by.Name, "")
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by, merchantID, "refund.outside", t.PaymentUID, fmt.Sprintf("ghi lại lần hoàn %s làm ở nơi khác; %s", FormatMoney(amount, t.Currency), note)); err != nil {
			return err
		}
		_, err = s.finishRefundTx(ctx, tx, f, "succeeded", "", "", "")
		return err
	})
}

// recheckOutside hỏi lại cổng về một lần hoàn làm ở nơi khác mà chưa xong.
func (s *Service) recheckOutside(ctx context.Context, f GatewayRefund) error {
	if _, err := s.db.Exec(store.Merchant(ctx, f.merchantID), `UPDATE refunds SET next_check_at=now() + interval '1 hour' WHERE id=$1`, f.id); err != nil {
		return err
	}
	t, err := s.GetTransaction(ctx, f.merchantID, f.TransactionRef)
	if err != nil {
		return err
	}
	_, _, err = s.SyncReversals(ctx, t)
	return err
}
