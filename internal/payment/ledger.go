package payment

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	EntryTopup  = "topup"
	EntryDebit  = "debit"
	EntryRefund = "refund"
)

// Entry là một dòng sổ cái kèm nguồn gốc của nó.
type Entry struct {
	ID                   int64
	AccountRef, Currency string
	Type                 string
	Amount, BalanceAfter int64
	At                   time.Time
	Ref                  string // mã giao dịch, chỉ có ở khoản nạp
	RequestID            string
	DebitRequestID       string // lần trừ được hoàn
	Description          string
	Refunded             int64 // tổng đã hoàn của một lần trừ
	Auto                 bool  // hệ thống tự nạp
	DebitID              int64 // chỉ có ở lần trừ
}

// CanRefund: lần trừ còn tiền chưa hoàn.
func (e Entry) CanRefund() bool { return e.DebitID != 0 && e.Refunded < -e.Amount }

type LedgerFilter struct {
	Account  string // đúng mã, rỗng là mọi tài khoản
	Type     string
	From, To *time.Time
	Before   int64 // chỉ lấy dòng có ID nhỏ hơn
	Limit    int
}

// ListLedger trả các dòng sổ cái, mới nhất trước.
func (s *Service) ListLedger(ctx context.Context, merchantID int64, f LedgerFilter) ([]Entry, error) {
	rows, err := s.db.Query(ctx, `SELECT l.id, w.account_ref, w.currency,
			CASE WHEN l.transaction_id IS NOT NULL THEN 'topup' WHEN l.debit_id IS NOT NULL THEN 'debit' ELSE 'refund' END,
			l.amount, l.balance_after, l.created_at, coalesce(t.ref,''), coalesce(t.request_id, d.request_id, f.request_id),
			coalesce(fd.request_id,''), coalesce(t.description, d.description, f.description), coalesce(d.refunded_amount,0), t.autopay_id IS NOT NULL, coalesce(d.id,0)
		FROM ledger_entries l JOIN wallets w ON w.id = l.wallet_id
		LEFT JOIN transactions t ON t.id = l.transaction_id
		LEFT JOIN wallet_debits d ON d.id = l.debit_id
		LEFT JOIN debit_refunds f ON f.id = l.refund_id
		LEFT JOIN wallet_debits fd ON fd.id = f.debit_id
		WHERE l.merchant_id=$1
			AND ($2 = '' OR l.wallet_id IN (SELECT id FROM wallets WHERE merchant_id=$1 AND account_ref=$2))
			AND ($3 = '' OR ($3 = 'topup' AND l.transaction_id IS NOT NULL) OR ($3 = 'debit' AND l.debit_id IS NOT NULL) OR ($3 = 'refund' AND l.refund_id IS NOT NULL))
			AND ($4::timestamptz IS NULL OR l.created_at >= $4) AND ($5::timestamptz IS NULL OR l.created_at < $5)
			AND ($6::bigint = 0 OR l.id < $6)
		ORDER BY l.id DESC LIMIT $7`, merchantID, f.Account, f.Type, f.From, f.To, f.Before, f.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}
