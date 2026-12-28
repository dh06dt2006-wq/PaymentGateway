package payment

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// addEvent ghi diễn biến và, khi giao dịch có kết quả, xếp webhook gửi về merchant.
// Gọi sau khi đã cập nhật dòng giao dịch, trong cùng transaction.
func (s *Service) addEvent(ctx context.Context, tx pgx.Tx, id int64, from, to, source, note string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO transaction_events (transaction_id, from_status, to_status, source, note)
		VALUES ($1,$2,$3,$4,$5)`, id, from, to, source, note); err != nil {
		return err
	}
	t, err := scanTx(tx.QueryRow(ctx, txSelect+`WHERE t.id=$1`, id))
	if err != nil {
		return err
	}
	if t.paymentID != 0 {
		return s.attemptChanged(ctx, tx, t, to)
	}
	if to == "review" { // chưa có kết quả, chờ người duyệt
		return nil
	}
	v := t.View()
	v.PayURL, v.QRData = "", ""
	return notify.Enqueue(ctx, tx, t.MerchantID, 0, id, "topup."+to, v)
}

const reasonRejected = "rejected"

// credit là nơi DUY NHẤT cộng tiền nạp. Trừ và hoàn lần trừ nằm ở debit.go. Người gọi phải đang giữ khoá dòng giao dịch;
// unique ledger_entries.transaction_id chặn cộng lần hai.
func credit(ctx context.Context, tx pgx.Tx, merchantID, txID int64, account, currency string, amount int64) error {
	var walletID, balance int64
	if err := tx.QueryRow(ctx, `INSERT INTO wallets (merchant_id, account_ref, currency, balance) VALUES ($1,$2,$3,$4)
		ON CONFLICT (merchant_id, account_ref, currency)
		DO UPDATE SET balance = wallets.balance + EXCLUDED.balance, updated_at = now()
		RETURNING id, balance`, merchantID, account, currency, amount).Scan(&walletID, &balance); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ledger_entries (merchant_id, wallet_id, transaction_id, amount, balance_after)
		VALUES ($1,$2,$3,$4,$5)`, merchantID, walletID, txID, amount, balance)
	return err
}

// settle áp kết quả từ cổng vào giao dịch. Webhook, bộ quét và nút Đồng bộ đều gọi hàm này.
// Tìm theo cả channelID nên key của kênh này không xác nhận được giao dịch kênh khác.
func (s *Service) settle(ctx context.Context, channelID int64, r gateway.Result, source string) (out gateway.Outcome, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id, merchantID, amount, paid, paymentID int64
		var status, reason, account, currency, paidCurrency string
		err := tx.QueryRow(ctx, `SELECT id, merchant_id, status, failure_reason, account_ref, amount, currency,
			coalesce(paid_amount,0), paid_currency, coalesce(payment_id,0) FROM transactions WHERE channel_id=$1 AND ref=$2 FOR UPDATE`, channelID, r.Ref).Scan(&id, &merchantID, &status, &reason, &account, &amount, &currency, &paid, &paidCurrency, &paymentID)
		if errors.Is(err, pgx.ErrNoRows) {
			out = gateway.OutcomeNotFound
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case status == "paid" || reason == reasonRejected: // đã chốt, kể cả do người từ chối
			out = gateway.OutcomeDuplicate
			return nil
		case status == "review": // chờ người duyệt; chỉ cập nhật khi cổng báo nhận thêm tiền
			out = gateway.OutcomeAmountMismatch
			if r.Status != gateway.StatusPaid || r.Currency != paidCurrency || r.Amount <= paid {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE transactions SET paid_amount=$2, updated_at=now() WHERE id=$1`, id, r.Amount); err != nil {
				return err
			}
			return s.addEvent(ctx, tx, id, status, "review", source, fmt.Sprintf("cổng báo tổng đã nhận %d %s, trước đó %d", r.Amount, r.Currency, paid))
		case r.Status == gateway.StatusFailed && status == "pending":
			out = gateway.OutcomeOK
			if _, err := tx.Exec(ctx, `UPDATE transactions SET status='failed', failure_reason=$2, provider_txn_id=$3,
				updated_at=now() WHERE id=$1`, id, "provider:"+r.RawCode, r.ProviderTxnID); err != nil {
				return err
			}
			return s.addEvent(ctx, tx, id, status, "failed", source, "mã cổng "+r.RawCode)
		case r.Status != gateway.StatusPaid:
			out = gateway.OutcomeOK
			return nil
		case r.Amount != amount || r.Currency != currency:
			out = gateway.OutcomeAmountMismatch
			if _, err := tx.Exec(ctx, `UPDATE transactions SET status='review', failure_reason='amount_mismatch',
				paid_amount=$2, paid_currency=$4, provider_txn_id=$3, updated_at=now() WHERE id=$1`, id, r.Amount, r.ProviderTxnID, r.Currency); err != nil {
				return err
			}
			return s.addEvent(ctx, tx, id, status, "review", source,
				fmt.Sprintf("yêu cầu %d %s, cổng báo %d %s", amount, currency, r.Amount, r.Currency))
		}

		out = gateway.OutcomeOK
		if _, err := tx.Exec(ctx, `UPDATE transactions SET status='paid', failure_reason='', paid_amount=$2,
			paid_currency=$4, provider_txn_id=$3, paid_at=now(), updated_at=now() WHERE id=$1`, id, r.Amount, r.ProviderTxnID, r.Currency); err != nil {
			return err
		}
		if paymentID == 0 {
			if err := credit(ctx, tx, merchantID, id, account, currency, r.Amount); err != nil {
				return err
			}
		}
		return s.addEvent(ctx, tx, id, status, "paid", source, "")
	})
	if err != nil {
		return gateway.OutcomeError, err
	}
	return out, nil
}

// total thay số tiền của một lần chuyển khoản bằng tổng cổng đã nhận, khi hai số có thể khác nhau.
func (s *Service) total(ctx context.Context, channelID int64, r gateway.Result) (gateway.Result, error) {
	if !r.SingleTransfer {
		return r, nil
	}
	t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.channel_id=$1 AND t.ref=$2`, channelID, r.Ref))
	if IsCode(err, CodeNotFound) || (err == nil && (t.Status == "paid" || (t.Status != "review" && t.Amount == r.Amount))) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	return s.QueryProvider(ctx, t)
}

// HandleWebhook xử lý một lần cổng gọi vào và trả lời theo chuẩn của cổng đó.
func (s *Service) HandleWebhook(ctx context.Context, channelUID string, req gateway.WebhookRequest) gateway.Reply {
	ch, err := s.channel(store.System(ctx), `uid=$1`, channelUID)
	ctx = store.Merchant(ctx, ch.MerchantID)
	if IsCode(err, CodeNotFound) {
		return gateway.Reply{Status: http.StatusNotFound, ContentType: "text/plain", Body: "not found"}
	}
	var p gateway.Provider
	var cfg gateway.Config
	if err == nil {
		p, cfg, err = s.open(ctx, ch)
	}
	if err != nil {
		s.log.Error("không mở được kênh cho webhook", "channel", channelUID, "err", err)
		return gateway.Reply{Status: http.StatusInternalServerError, ContentType: "text/plain", Body: "error"}
	}

	res, err := p.ParseWebhook(cfg, req)
	var out gateway.Outcome
	switch {
	case errors.Is(err, gateway.ErrInvalidSignature):
		out = gateway.OutcomeInvalidSignature
	case errors.Is(err, gateway.ErrIgnored):
		out = gateway.OutcomeIgnored
	case err != nil:
		out = gateway.OutcomeBadRequest
	default:
		ref := res.Ref
		if res.CardSession != "" {
			if out, err = s.completeCard(ctx, ch.ID, ref, res.CardSession); err != nil {
				out = gateway.OutcomeError
				s.log.Error("lưu thẻ lỗi", "card", ref, "err", err)
			}
			break
		}
		if res, err = s.total(ctx, ch.ID, res); err == nil {
			out, err = s.settle(ctx, ch.ID, res, "webhook")
		}
		if err != nil {
			out = gateway.OutcomeError
			s.log.Error("quyết toán lỗi", "ref", ref, "err", err)
		}
		res.Ref = ref
	}

	payload := req.Query.Encode()
	if len(req.Body) > 0 {
		payload = string(req.Body)
	}
	limit := 64 << 10
	if out == gateway.OutcomeInvalidSignature || out == gateway.OutcomeBadRequest {
		limit = 2 << 10 // chưa xác thực: không cho kẻ lạ làm phình database
	}
	payload = strings.ReplaceAll(strings.ToValidUTF8(payload[:min(len(payload), limit)], "?"), "\x00", "?")
	if _, err := s.db.Exec(ctx, `INSERT INTO webhook_events (channel_id, ref, payload, outcome) VALUES ($1,$2,$3,$4)`,
		ch.ID, res.Ref, payload, string(out)); err != nil {
		s.log.Error("không lưu được nhật ký webhook", "ref", res.Ref, "err", err)
	}
	return p.WebhookReply(out)
}

// PollPolicy điều khiển bộ quét giao dịch chờ.
type PollPolicy struct {
	MinAge, Interval time.Duration // tuổi tối thiểu, khoảng cách giữa hai lần hỏi
	ExpireGrace      time.Duration // chờ thêm sau hạn khi cổng báo chưa thanh toán
	ErrorGrace       time.Duration // chờ thêm sau hạn khi cổng liên tục lỗi
	Batch            int
}

var DefaultPollPolicy = PollPolicy{MinAge: 2 * time.Minute, Interval: 5 * time.Minute,
	ExpireGrace: 15 * time.Minute, ErrorGrace: 24 * time.Hour, Batch: 50}

// job là một dòng mà tiến trình nền vừa nhận.
type job struct{ MerchantID, ID int64 }

// PollPending hỏi lại cổng các giao dịch chờ, để mất webhook không làm mất tiền.
func (s *Service) PollPending(ctx context.Context, pol PollPolicy) (int, error) {
	// Đặt last_checked_at ngay lúc nhận việc để các bản chạy song song không trùng nhau.
	rows, err := s.db.Query(store.System(ctx), `UPDATE transactions SET last_checked_at=now(), sync_requested_at=NULL WHERE id IN (
		SELECT id FROM (SELECT id FROM transactions WHERE sync_requested_at IS NOT NULL ORDER BY sync_requested_at, id LIMIT $3 FOR UPDATE SKIP LOCKED) asked
		UNION ALL SELECT id FROM (SELECT id FROM transactions WHERE status='pending' AND sync_requested_at IS NULL
		AND created_at <= now() - make_interval(secs => $1)
		AND (last_checked_at IS NULL OR last_checked_at <= now() - make_interval(secs => $2))
		ORDER BY last_checked_at NULLS FIRST, id LIMIT $3 FOR UPDATE SKIP LOCKED) due) RETURNING merchant_id, id`,
		pol.MinAge.Seconds(), pol.Interval.Seconds(), pol.Batch)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if err != nil {
		return 0, err
	}
	for _, j := range ids {
		ctx, id := store.Merchant(ctx, j.MerchantID), j.ID
		if ctx.Err() != nil {
			return len(ids), ctx.Err()
		}
		t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.id=$1`, id))
		if err != nil {
			return len(ids), err
		}
		grace := pol.ExpireGrace
		if err := s.sync(ctx, t, "poll"); err != nil {
			s.log.Warn("hỏi lại cổng lỗi", "ref", t.Ref, "err", err)
			grace = pol.ErrorGrace
		}
		if time.Since(t.ExpiresAt) >= grace {
			if err := s.expire(ctx, id); err != nil {
				return len(ids), err
			}
		}
	}
	return len(ids), nil
}

func (s *Service) expire(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE transactions SET status='expired', updated_at=now() WHERE id=$1 AND status='pending'`, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.addEvent(ctx, tx, id, "pending", "expired", "poll", "")
	})
}

// QueryProvider hỏi cổng kết quả một giao dịch, không thay đổi gì.
func (s *Service) QueryProvider(ctx context.Context, t Transaction) (r gateway.Result, err error) {
	ch, err := s.channel(ctx, `id=$1`, t.ChannelID)
	if err != nil {
		return r, err
	}
	p, cfg, err := s.open(ctx, ch)
	if err != nil {
		return r, err
	}
	var refunded int64
	if err := s.db.QueryRow(ctx, `SELECT coalesce(sum(amount),0)::bigint FROM refunds WHERE transaction_id=$1 AND status <> 'failed'`, t.ID).Scan(&refunded); err != nil {
		return r, err
	}
	qctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	r, err = p.Query(qctx, cfg, gateway.QueryRequest{Refunded: refunded, Ref: t.Ref, ProviderOrderID: t.ProviderOrderID,
		Amount: t.Amount, Currency: t.Currency, CreatedAt: t.CreatedAt, Card: t.card})
	if err == nil && r.Ref != t.Ref {
		err = fmt.Errorf("cổng trả kết quả của mã khác: %q", r.Ref)
	}
	return r, err
}

// sync hỏi cổng kết quả một giao dịch rồi quyết toán.
func (s *Service) sync(ctx context.Context, t Transaction, source string) error {
	r, err := s.QueryProvider(ctx, t)
	if err != nil {
		return err
	}
	_, err = s.settle(ctx, t.ChannelID, r, source)
	return err
}

// OnReturn được gọi khi khách quay về từ cổng: hỏi lại cổng (tối đa 5 giây một
// lần cho mỗi giao dịch) rồi trả trạng thái mới nhất.
func (s *Service) OnReturn(ctx context.Context, ref string) (Transaction, error) {
	ctx, err := s.owned(ctx, "transactions", "ref", ref)
	if err != nil {
		return Transaction{}, err
	}
	tag, err := s.db.Exec(ctx, `UPDATE transactions SET last_checked_at=now() WHERE ref=$1 AND status='pending'
		AND (last_checked_at IS NULL OR last_checked_at < now() - interval '5 seconds')`, ref)
	if err != nil {
		return Transaction{}, err
	}
	t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.ref=$1`, ref))
	if err != nil || tag.RowsAffected() == 0 {
		return t, err
	}
	sctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := s.sync(sctx, t, "return"); err != nil {
		s.log.Warn("hỏi lại cổng khi khách quay về lỗi", "ref", ref, "err", err)
		return t, nil
	}
	return scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.ref=$1`, ref))
}
