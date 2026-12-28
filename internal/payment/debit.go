package payment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
)

type DebitRequest struct {
	RequestID   string `json:"request_id"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	Description string `json:"description"`
}

type Debit struct {
	RequestID    string    `json:"request_id"`
	AccountRef   string    `json:"account_ref"`
	Amount       int64     `json:"amount"`
	Currency     string    `json:"currency"`
	Description  string    `json:"description"`
	Refunded     int64     `json:"refunded_amount"`
	BalanceAfter int64     `json:"balance_after"`
	CreatedAt    time.Time `json:"created_at"`
}

// DebitWallet là nơi DUY NHẤT giảm số dư. Cùng request_id chỉ trừ một lần; không bao giờ trừ quá số dư.
func (s *Service) DebitWallet(ctx context.Context, caller Caller, account string, r DebitRequest) (d Debit, created bool, err error) {
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("account_ref", account, 100, true),
		checkText("currency", r.Currency, 3, true), checkText("description", r.Description, 200, false)); err != nil {
		return d, false, errf(CodeInvalid, "%s", err.Error())
	}
	if r.Amount <= 0 || r.Amount > maxAmount {
		return d, false, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO wallet_debits (merchant_id, api_key_id, request_id, account_ref, currency, amount, description)
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT ON CONSTRAINT wallet_debits_request_key DO NOTHING RETURNING id`,
			caller.MerchantID, caller.APIKeyID, r.RequestID, account, r.Currency, r.Amount, r.Description).Scan(&id)
		if err == nil {
			created = true
			var wallet, balance int64
			err = tx.QueryRow(ctx, `UPDATE wallets SET balance = balance - $4, updated_at = now()
				WHERE merchant_id=$1 AND account_ref=$2 AND currency=$3 AND balance >= $4 RETURNING id, balance`,
				caller.MerchantID, account, r.Currency, r.Amount).Scan(&wallet, &balance)
			if errors.Is(err, pgx.ErrNoRows) { // rollback cả dòng wallet_debits để gửi lại được sau khi nạp thêm
				return errf(CodeBalance, "số dư không đủ")
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ledger_entries (merchant_id, wallet_id, debit_id, amount, balance_after)
				VALUES ($1,$2,$3,$4,$5)`, caller.MerchantID, wallet, id, -r.Amount, balance); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return tx.QueryRow(ctx, `SELECT d.request_id, d.account_ref, d.amount, d.currency, d.description, d.refunded_amount, l.balance_after, d.created_at
			FROM wallet_debits d JOIN ledger_entries l ON l.debit_id = d.id WHERE d.merchant_id=$1 AND d.request_id=$2`,
			caller.MerchantID, r.RequestID).Scan(&d.RequestID, &d.AccountRef, &d.Amount, &d.Currency, &d.Description, &d.Refunded, &d.BalanceAfter, &d.CreatedAt)
	})
	if err != nil {
		return Debit{}, false, err
	}
	if d.AccountRef != account || d.Amount != r.Amount || d.Currency != r.Currency || d.Description != r.Description {
		return Debit{}, false, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return d, created, nil
}

type RefundRequest struct {
	RequestID      string `json:"request_id"`
	DebitRequestID string `json:"debit_request_id"`
	Amount         int64  `json:"amount"`
	Description    string `json:"description"`
}

type Refund struct {
	RequestID      string    `json:"request_id"`
	DebitRequestID string    `json:"debit_request_id"`
	AccountRef     string    `json:"account_ref"`
	Amount         int64     `json:"amount"`
	Currency       string    `json:"currency"`
	Description    string    `json:"description"`
	DebitAmount    int64     `json:"debit_amount"`
	RefundedAmount int64     `json:"refunded_amount"` // tổng đã hoàn của lần trừ, tính đến hiện tại
	BalanceAfter   int64     `json:"balance_after"`
	CreatedAt      time.Time `json:"created_at"`
}

// RefundDebit cộng lại số dư cho một lần trừ, một phần hoặc toàn bộ. Tổng các lần hoàn
// không vượt quá số đã trừ; cùng request_id chỉ hoàn một lần. Không động tới thẻ hay cổng.
func (s *Service) RefundDebit(ctx context.Context, caller Caller, account string, r RefundRequest) (Refund, bool, error) {
	return s.refund(ctx, caller.MerchantID, &caller.APIKeyID, audit.Actor{}, account, r)
}

// AdminDebit là một lần trừ nhìn từ trang quản trị.
type AdminDebit struct {
	ID int64
	Debit
}

func (d AdminDebit) Remaining() int64 { return d.Amount - d.Refunded }

func (s *Service) GetDebit(ctx context.Context, merchantID, id int64) (AdminDebit, error) {
	d := AdminDebit{ID: id}
	err := s.db.QueryRow(ctx, `SELECT d.request_id, d.account_ref, d.amount, d.currency, d.description, d.refunded_amount, l.balance_after, d.created_at
		FROM wallet_debits d JOIN ledger_entries l ON l.debit_id = d.id WHERE d.merchant_id=$1 AND d.id=$2`, merchantID, id).
		Scan(&d.RequestID, &d.AccountRef, &d.Amount, &d.Currency, &d.Description, &d.Refunded, &d.BalanceAfter, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errf(CodeNotFound, "không có lần trừ này")
	}
	return d, err
}

// AdminRefund hoàn từ trang quản trị: bắt buộc có lý do, ghi nhật ký và báo cho hệ thống
// của merchant, vì nơi đó không tự gọi nên không biết số dư đã đổi.
func (s *Service) AdminRefund(ctx context.Context, by audit.Actor, merchantID, debitID int64, requestID string, amount int64, reason string) error {
	if reason = strings.TrimSpace(reason); reason == "" {
		return errf(CodeInvalid, "cần ghi lý do hoàn")
	}
	d, err := s.GetDebit(ctx, merchantID, debitID)
	if err != nil {
		return err
	}
	_, _, err = s.refund(ctx, merchantID, nil, by, d.AccountRef, RefundRequest{RequestID: requestID, DebitRequestID: d.RequestID, Amount: amount, Description: reason})
	return err
}

// refund: keyID là nil khi người quản trị by thực hiện.
func (s *Service) refund(ctx context.Context, merchantID int64, keyID *int64, by audit.Actor, account string, r RefundRequest) (f Refund, created bool, err error) {
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("debit_request_id", r.DebitRequestID, 100, true),
		checkText("account_ref", account, 100, true), checkText("description", r.Description, 200, false)); err != nil {
		return f, false, errf(CodeInvalid, "%s", err.Error())
	}
	if r.Amount <= 0 || r.Amount > maxAmount {
		return f, false, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Khoá lần trừ để các yêu cầu hoàn đồng thời xếp hàng.
		var debit, amount, refunded int64
		var currency string
		err := tx.QueryRow(ctx, `SELECT id, amount, refunded_amount, currency FROM wallet_debits
			WHERE merchant_id=$1 AND account_ref=$2 AND request_id=$3 FOR UPDATE`, merchantID, account, r.DebitRequestID).Scan(&debit, &amount, &refunded, &currency)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "tài khoản này không có lần trừ %s", r.DebitRequestID)
		}
		if err != nil {
			return err
		}
		var id int64
		err = tx.QueryRow(ctx, `INSERT INTO debit_refunds (merchant_id, api_key_id, debit_id, request_id, amount, description)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT ON CONSTRAINT debit_refunds_request_key DO NOTHING RETURNING id`,
			merchantID, keyID, debit, r.RequestID, r.Amount, r.Description).Scan(&id)
		if err == nil {
			if r.Amount > amount-refunded {
				return errf(CodeRefundExceeds, "chỉ còn hoàn được %d %s cho lần trừ này", amount-refunded, currency)
			}
			created = true
			if _, err := tx.Exec(ctx, `UPDATE wallet_debits SET refunded_amount = refunded_amount + $2 WHERE id=$1`, debit, r.Amount); err != nil {
				return err
			}
			var wallet, balance int64
			if err := tx.QueryRow(ctx, `UPDATE wallets SET balance = balance + $4, updated_at = now()
				WHERE merchant_id=$1 AND account_ref=$2 AND currency=$3 RETURNING id, balance`, merchantID, account, currency, r.Amount).Scan(&wallet, &balance); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ledger_entries (merchant_id, wallet_id, refund_id, amount, balance_after)
				VALUES ($1,$2,$3,$4,$5)`, merchantID, wallet, id, r.Amount, balance); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT f.request_id, d.request_id, d.account_ref, f.amount, d.currency, f.description, d.amount, d.refunded_amount, l.balance_after, f.created_at
			FROM debit_refunds f JOIN wallet_debits d ON d.id = f.debit_id JOIN ledger_entries l ON l.refund_id = f.id WHERE f.merchant_id=$1 AND f.request_id=$2`,
			merchantID, r.RequestID).Scan(&f.RequestID, &f.DebitRequestID, &f.AccountRef, &f.Amount, &f.Currency, &f.Description, &f.DebitAmount, &f.RefundedAmount, &f.BalanceAfter, &f.CreatedAt)
		if err != nil || !created || keyID != nil {
			return err
		}
		if err := audit.Write(ctx, tx, by, merchantID, "debit.refund", r.DebitRequestID, fmt.Sprintf("%s, hoàn %d %s; %s", account, r.Amount, currency, r.Description)); err != nil {
			return err
		}
		return notify.Enqueue(ctx, tx, merchantID, 0, 0, "debit.refunded", f)
	})
	if err != nil {
		return Refund{}, false, err
	}
	if f.DebitRequestID != r.DebitRequestID || f.Amount != r.Amount || f.Description != r.Description {
		return Refund{}, false, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return f, created, nil
}
