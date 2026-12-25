package payment

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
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
		return tx.QueryRow(ctx, `SELECT d.request_id, d.account_ref, d.amount, d.currency, d.description, l.balance_after, d.created_at
			FROM wallet_debits d JOIN ledger_entries l ON l.debit_id = d.id WHERE d.merchant_id=$1 AND d.request_id=$2`,
			caller.MerchantID, r.RequestID).Scan(&d.RequestID, &d.AccountRef, &d.Amount, &d.Currency, &d.Description, &d.BalanceAfter, &d.CreatedAt)
	})
	if err != nil {
		return Debit{}, false, err
	}
	if d.AccountRef != account || d.Amount != r.Amount || d.Currency != r.Currency || d.Description != r.Description {
		return Debit{}, false, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return d, created, nil
}
