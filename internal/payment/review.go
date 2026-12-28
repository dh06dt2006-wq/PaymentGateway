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
)

// CanSync: giao dịch chưa chốt thì còn hỏi lại cổng được.
func (t Transaction) CanSync() bool {
	return t.Status == "pending" || t.Status == "expired" || t.Status == "review" || (t.Status == "failed" && t.FailureReason != reasonRejected)
}

// CanApprove: chỉ duyệt cộng khi cổng báo số tiền dương, đúng tiền tệ.
func (t Transaction) CanApprove() bool {
	return t.Status == "review" && t.PaidAmount != nil && *t.PaidAmount > 0 && t.PaidCurrency == t.Currency
}

// SyncNow hỏi lại cổng theo yêu cầu của người vận hành. Tiến trình không gọi được cổng thì xếp hàng cho
// worker làm; khi đó trạng thái trả về vẫn là trạng thái cũ.
func (s *Service) SyncNow(ctx context.Context, by audit.Actor, merchantID int64, ref string) (Transaction, error) {
	t, err := s.GetTransaction(ctx, merchantID, ref)
	if err != nil {
		return t, err
	}
	if !t.CanSync() {
		return t, errf(CodeInvalid, "giao dịch đã chốt")
	}
	if err := audit.Write(ctx, s.db, by, merchantID, "transaction.sync", ref, ""); err != nil {
		return t, err
	}
	if !s.CanCallProviders() {
		_, err := s.db.Exec(ctx, `UPDATE transactions SET sync_requested_at=now() WHERE id=$1`, t.ID)
		return t, err
	}
	if err := s.sync(ctx, t, "admin:"+by.Name); err != nil {
		s.log.Warn("đồng bộ thủ công lỗi", "ref", ref, "err", err)
		return t, errf(CodeProvider, "không hỏi được cổng, giao dịch giữ nguyên")
	}
	return s.GetTransaction(ctx, merchantID, ref)
}

// ResolveReview duyệt (nhận đúng số tiền cổng báo) hoặc từ chối giao dịch lệch tiền.
func (s *Service) ResolveReview(ctx context.Context, by audit.Actor, merchantID int64, ref string, approve bool, note string) error {
	if note = strings.TrimSpace(note); note == "" || len(note) > 1000 {
		return errf(CodeInvalid, "cần ghi lý do (tối đa 1000 ký tự)")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		t := Transaction{Ref: ref}
		err := tx.QueryRow(ctx, `SELECT id, status, account_ref, currency, paid_amount, paid_currency, coalesce(payment_id,0) FROM transactions
			WHERE merchant_id=$1 AND ref=$2 FOR UPDATE`, merchantID, ref).
			Scan(&t.ID, &t.Status, &t.AccountRef, &t.Currency, &t.PaidAmount, &t.PaidCurrency, &t.paymentID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "không có giao dịch này")
		}
		if err != nil {
			return err
		}
		if t.Status != "review" {
			return errf(CodeInvalid, "giao dịch không còn ở trạng thái cần kiểm tra")
		}
		source := "admin:" + by.Name
		if !approve {
			if _, err := tx.Exec(ctx, `UPDATE transactions SET status='failed', failure_reason=$2, updated_at=now() WHERE id=$1`, t.ID, reasonRejected); err != nil {
				return err
			}
			if err := s.addEvent(ctx, tx, t.ID, "review", "failed", source, note); err != nil {
				return err
			}
			return audit.Write(ctx, tx, by, merchantID, "review.reject", ref, note)
		}
		if !t.CanApprove() {
			return errf(CodeInvalid, "cổng báo sai tiền tệ hoặc số tiền không hợp lệ, chỉ có thể từ chối")
		}
		if _, err := tx.Exec(ctx, `UPDATE transactions SET status='paid', failure_reason='', paid_at=now(), updated_at=now() WHERE id=$1`, t.ID); err != nil {
			return err
		}
		if t.paymentID == 0 {
			if err := credit(ctx, tx, merchantID, t.ID, t.AccountRef, t.Currency, *t.PaidAmount); err != nil {
				return err
			}
		}
		if err := s.addEvent(ctx, tx, t.ID, "review", "paid", source, note); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "review.approve", ref, fmt.Sprintf("nhận %d %s; %s", *t.PaidAmount, t.Currency, note))
	})
}

type (
	Event struct {
		From, To, Source, Note string
		At                     time.Time
	}
	WebhookLog struct {
		Outcome gateway.Outcome
		Payload string
		At      time.Time
	}
	Ledger struct {
		Amount, BalanceAfter int64
		At                   time.Time
	}
	Detail struct {
		Events   []Event
		Webhooks []WebhookLog
		Ledger   []Ledger
	}
)

// TransactionDetail trả lịch sử của một giao dịch đã được kiểm tra quyền.
func (s *Service) TransactionDetail(ctx context.Context, t Transaction) (d Detail, err error) {
	rows, _ := s.db.Query(ctx, `SELECT from_status, to_status, source, note, created_at FROM transaction_events WHERE transaction_id=$1 ORDER BY id`, t.ID)
	if d.Events, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Event]); err != nil {
		return d, err
	}
	// Lọc cả theo kênh: webhook của kênh khác có thể mang cùng ref.
	rows, _ = s.db.Query(ctx, `SELECT outcome, payload, created_at FROM webhook_events WHERE channel_id=$1 AND ref=$2 AND ref <> '' ORDER BY id DESC LIMIT 50`, t.ChannelID, t.Ref)
	if d.Webhooks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WebhookLog]); err != nil {
		return d, err
	}
	rows, _ = s.db.Query(ctx, `SELECT amount, balance_after, created_at FROM ledger_entries WHERE transaction_id=$1`, t.ID)
	d.Ledger, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Ledger])
	return d, err
}

type Summary struct {
	Review, Pending, PaidToday int64
	Amounts                    []Balance // tổng đã thu hôm nay theo tiền tệ
}

// Today tóm tắt tình hình từ 0 giờ theo giờ Việt Nam.
func (s *Service) Today(ctx context.Context, merchantID int64) (sum Summary, err error) {
	y, m, d := time.Now().In(vnTime).Date()
	from := time.Date(y, m, d, 0, 0, 0, 0, vnTime)
	if err = s.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='review'), count(*) FILTER (WHERE status='pending')
		FROM transactions WHERE merchant_id=$1 AND status IN ('review','pending')`, merchantID).Scan(&sum.Review, &sum.Pending); err != nil {
		return sum, err
	}
	rows, _ := s.db.Query(ctx, `SELECT paid_currency, sum(paid_amount)::bigint, count(*) FROM transactions
		WHERE merchant_id=$1 AND status='paid' AND paid_at >= $2 GROUP BY paid_currency ORDER BY paid_currency`, merchantID, from)
	var b Balance
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&b.Currency, &b.Balance, &n}, func() error {
		sum.Amounts, sum.PaidToday = append(sum.Amounts, b), sum.PaidToday+n
		return nil
	})
	return sum, err
}
