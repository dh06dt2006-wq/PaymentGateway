package payment

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Dữ liệu của người trả tiền: mã khách, nội dung, lý do hoàn, tin gốc của cổng và của webhook. Ẩn danh là xoá những thứ
// đó và giữ số tiền, trạng thái, mã giao dịch, vì sổ sách kế toán và đối soát vẫn cần.

// MinRetention là số ngày ngắn nhất: khách còn hoàn tiền hay khiếu nại được thì còn cần biết họ là ai.
const MinRetention = 90

// AnonymizeBatch là số khoản tối đa mỗi merchant một lượt.
const AnonymizeBatch = 200

func (s *Service) Retention(ctx context.Context, merchantID int64) (days int, err error) {
	err = s.db.QueryRow(ctx, `SELECT retention_days FROM merchants WHERE id=$1`, merchantID).Scan(&days)
	return days, err
}

// SetRetention đặt số ngày giữ dữ liệu của người trả tiền; 0 là giữ mãi.
func (s *Service) SetRetention(ctx context.Context, by audit.Actor, merchantID int64, days int) error {
	if days != 0 && (days < MinRetention || days > 36500) {
		return errf(CodeInvalid, "số ngày phải là 0 (giữ mãi) hoặc từ %d trở lên", MinRetention)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE merchants SET retention_days=$2 WHERE id=$1`, merchantID, days); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "privacy.retention", "retention_days", fmt.Sprintf("%d ngày", days))
	})
}

// settled: khoản đã xong hẳn, không còn việc gì cần biết khách là ai.
const settled = `p.status NOT IN ('pending','review') AND NOT EXISTS (SELECT 1 FROM transactions t WHERE t.payment_id=p.id AND t.status IN ('pending','review'))
	AND NOT EXISTS (SELECT 1 FROM refunds f WHERE f.payment_id=p.id AND f.status='pending')
	AND NOT EXISTS (SELECT 1 FROM disputes d WHERE d.payment_id=p.id AND d.status IN ('inquiry','open'))
	AND NOT EXISTS (SELECT 1 FROM transactions t JOIN outbox o ON o.transaction_id=t.id WHERE t.payment_id=p.id AND o.delivered_at IS NULL AND o.created_at > now() - interval '7 days')`

// Anonymize ẩn danh một lô khoản quá hạn giữ của mọi merchant. Trả số khoản đã làm; đủ một lô thì gọi tiếp.
func (s *Service) Anonymize(ctx context.Context) (int, error) {
	rows, err := s.db.Query(store.System(ctx), `SELECT id, retention_days FROM merchants WHERE retention_days > 0 ORDER BY id`)
	if err != nil {
		return 0, err
	}
	type due struct {
		ID   int64
		Days int
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	total := 0
	for _, m := range all {
		var n int
		if n, err = s.anonymizeOld(store.Merchant(ctx, m.ID), m.ID, m.Days); err != nil {
			return total, err
		}
		total = max(total, n)
	}
	return total, err
}

func (s *Service) anonymizeOld(ctx context.Context, merchantID int64, days int) (n int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		n, err = anonymize(ctx, tx, `SELECT p.id FROM payments p WHERE p.merchant_id=$1 AND p.anonymized_at IS NULL AND p.created_at < now() - make_interval(days => $2)
			AND `+settled+` ORDER BY p.created_at LIMIT $3`, merchantID, days, AnonymizeBatch)
		if err != nil {
			return err
		}
		for _, q := range []string{
			// Giao dịch nạp số dư của bản cũ không thuộc thanh toán nào.
			`UPDATE transactions SET account_ref='', description='', return_url='', pay_url='', qr_data='' WHERE merchant_id=$1 AND payment_id IS NULL AND account_ref <> ''
				AND status NOT IN ('pending','review') AND created_at < now() - make_interval(days => $2)`,
			`UPDATE wallet_debits SET account_ref='', description='' WHERE merchant_id=$1 AND account_ref <> '' AND created_at < now() - make_interval(days => $2)`,
			`UPDATE wallets SET account_ref='#' || id WHERE merchant_id=$1 AND account_ref <> '#' || id AND updated_at < now() - make_interval(days => $2)`,
			// Tin gốc quá hạn, kể cả tin không khớp giao dịch nào.
			`UPDATE webhook_events SET payload='' WHERE payload <> '' AND channel_id IN (SELECT id FROM channels WHERE merchant_id=$1) AND created_at < now() - make_interval(days => $2)`,
			`DELETE FROM outbox WHERE merchant_id=$1 AND created_at < now() - make_interval(days => $2)`,
			`UPDATE cards SET account_ref='', brand='', last4='', return_url='', setup_url='' WHERE merchant_id=$1 AND account_ref <> '' AND status IN ('removed','expired')
				AND updated_at < now() - make_interval(days => $2)`,
			`UPDATE autopays SET account_ref='' WHERE merchant_id=$1 AND account_ref <> '' AND status='cancelled' AND next_run_at < now() - make_interval(days => $2)`,
		} {
			if _, err := tx.Exec(ctx, q, merchantID, days); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// anonymize xoá dữ liệu của người trả tiền ở các khoản mà câu pick chọn. Khoá giao dịch trước, thanh toán sau, như lúc
// quyết toán, rồi mới xét lại điều kiện: một webhook tới đúng lúc này vẫn thắng.
func anonymize(ctx context.Context, tx pgx.Tx, pick string, args ...any) (int, error) {
	rows, _ := tx.Query(ctx, pick, args...)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM transactions WHERE payment_id=ANY($1) ORDER BY id FOR UPDATE`, ids); err != nil {
		return 0, err
	}
	rows, _ = tx.Query(ctx, `UPDATE payments p SET account_ref='', description='', return_url='', anonymized_at=now() WHERE p.id=ANY($1) AND `+settled+` RETURNING p.id`, ids)
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		return 0, err
	}
	for _, q := range []string{
		`UPDATE transactions SET account_ref='', description='', return_url='', pay_url='', qr_data='' WHERE payment_id=ANY($1)`,
		`UPDATE refunds SET reason='', note='' WHERE payment_id=ANY($1)`,
		`UPDATE webhook_events SET payload='' WHERE ref IN (SELECT ref FROM transactions WHERE payment_id=ANY($1))`,
		`DELETE FROM outbox WHERE transaction_id IN (SELECT id FROM transactions WHERE payment_id=ANY($1))`,
	} {
		if _, err := tx.Exec(ctx, q, ids); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// CustomerData là mọi thứ hệ thống giữ về một người trả tiền, để giao lại khi họ hỏi.
type CustomerData struct {
	AccountRef string            `json:"account_ref"`
	Payments   []CustomerPayment `json:"payments"`
	Cards      []Card            `json:"cards"`
	Autopays   []Autopay         `json:"autopays"`
}

type CustomerPayment struct {
	PaymentView
	Attempts []CustomerAttempt `json:"attempts"`
	Refunds  []GatewayRefund   `json:"refunds,omitempty"`
}

type CustomerAttempt struct {
	Ref           string `json:"ref"`
	Channel       string `json:"channel"`
	Status        string `json:"status"`
	Amount        int64  `json:"amount"`
	PaidAmount    *int64 `json:"paid_amount"`
	ProviderTxnID string `json:"provider_txn_id"`
}

// Customer gom dữ liệu theo mã khách mà ứng dụng của merchant đã gửi lên.
func (s *Service) Customer(ctx context.Context, merchantID int64, account string) (d CustomerData, err error) {
	d = CustomerData{AccountRef: account, Payments: []CustomerPayment{}, Cards: []Card{}, Autopays: []Autopay{}}
	if err := checkText("mã khách", account, 100, true); err != nil {
		return d, err
	}
	rows, _ := s.db.Query(ctx, paymentSelect+`WHERE p.merchant_id=$1 AND p.account_ref=$2 ORDER BY p.id DESC`, merchantID, account)
	payments, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) { return s.scanPayment(r) })
	if err != nil {
		return d, err
	}
	for _, p := range payments {
		c := CustomerPayment{PaymentView: p.View(), Attempts: []CustomerAttempt{}}
		attempts, err := s.Attempts(ctx, p.ID)
		if err != nil {
			return d, err
		}
		for _, t := range attempts {
			c.Attempts = append(c.Attempts, CustomerAttempt{t.Ref, t.ChannelCode, t.Status, t.Amount, t.PaidAmount, t.ProviderTxnID})
		}
		if c.Refunds, err = s.refunds(ctx, `WHERE f.payment_id=$1`, p.ID); err != nil {
			return d, err
		}
		d.Payments = append(d.Payments, c)
	}
	rows, _ = s.db.Query(ctx, cardSelect+`WHERE k.merchant_id=$1 AND k.account_ref=$2 ORDER BY k.id DESC`, merchantID, account)
	cards, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Card, error) { return scanCard(r) })
	if err != nil {
		return d, err
	}
	d.Cards = append(d.Cards, cards...)
	rows, _ = s.db.Query(ctx, autopaySelect+`WHERE a.merchant_id=$1 AND a.account_ref=$2 ORDER BY a.id DESC`, merchantID, account)
	autopays, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Autopay, error) { return scanAutopay(r) })
	if err != nil {
		return d, err
	}
	d.Autopays = append(d.Autopays, autopays...)
	return d, nil
}

// ExportCustomer là Customer kèm một dòng nhật ký.
func (s *Service) ExportCustomer(ctx context.Context, by audit.Actor, merchantID int64, account string) (CustomerData, error) {
	d, err := s.Customer(ctx, merchantID, account)
	if err != nil {
		return d, err
	}
	return d, audit.Write(ctx, s.db, by, merchantID, "customer.export", fmt.Sprintf("%d thanh toán", len(d.Payments)), "")
}

// EraseCustomer gỡ thẻ, dừng lịch trừ thẻ rồi ẩn danh mọi khoản của một khách. Không lấy lại được. Nhật ký không ghi mã khách, vì
// ghi lại thì chưa phải là đã xoá.
func (s *Service) EraseCustomer(ctx context.Context, by audit.Actor, merchantID int64, account string) (int, error) {
	d, err := s.Customer(ctx, merchantID, account)
	if err != nil {
		return 0, err
	}
	if len(d.Payments)+len(d.Cards)+len(d.Autopays) == 0 {
		return 0, errf(CodeNotFound, "không có dữ liệu nào của khách này")
	}
	var busy []string
	rows, _ := s.db.Query(ctx, `SELECT p.uid FROM payments p WHERE p.merchant_id=$1 AND p.account_ref=$2 AND NOT (`+settled+`) LIMIT 5`, merchantID, account)
	if busy, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return 0, err
	}
	if len(busy) > 0 {
		return 0, errf(CodeInvalid, "còn khoản chưa xong: %s. Chờ có kết quả thanh toán, hoàn tiền, khiếu nại và gửi xong webhook rồi làm lại", strings.Join(busy, ", "))
	}
	for _, k := range d.Cards {
		if k.Status == "removed" {
			continue
		}
		if err := s.RemoveCard(ctx, by, merchantID, k.UID); err != nil && !IsCode(err, CodeNotFound) {
			return 0, err
		}
	}
	n := 0
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if n, err = anonymize(ctx, tx, `SELECT id FROM payments WHERE merchant_id=$1 AND account_ref=$2`, merchantID, account); err != nil {
			return err
		}
		for _, q := range []string{
			`UPDATE webhook_events SET payload='' WHERE ref IN (SELECT uid FROM cards WHERE merchant_id=$1 AND account_ref=$2)`, // tin về việc lưu thẻ
			`UPDATE autopays SET account_ref='', status='cancelled' WHERE merchant_id=$1 AND account_ref=$2`,
			`UPDATE cards SET account_ref='', brand='', last4='', return_url='', setup_url='' WHERE merchant_id=$1 AND account_ref=$2 AND status <> 'active'`,
			`UPDATE payment_links SET account_ref='', enabled=false WHERE merchant_id=$1 AND account_ref=$2`,
			`UPDATE transactions SET account_ref='', description='', return_url='', pay_url='', qr_data='' WHERE merchant_id=$1 AND account_ref=$2 AND payment_id IS NULL`,
			`UPDATE wallet_debits SET account_ref='', description='' WHERE merchant_id=$1 AND account_ref=$2`,
			`UPDATE wallets SET account_ref='#' || id WHERE merchant_id=$1 AND account_ref=$2`,
			`DELETE FROM outbox WHERE merchant_id=$1 AND payload::jsonb #>> '{data,account_ref}' = $2`, // gồm cả tin về thẻ, lịch trừ thẻ và khoản hết hạn mà khách chưa chọn cổng
		} {
			if _, err := tx.Exec(ctx, q, merchantID, account); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, by, merchantID, "customer.erase", fmt.Sprintf("%d thanh toán, %d thẻ", n, len(d.Cards)), "")
	})
	return n, err
}
