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
	// Khoản nạp số dư còn dang dở lúc nâng cấp lên bản không có ví: tiền vẫn có thể về, nên vẫn phải báo.
	v := t.View()
	v.PayURL, v.QRData = "", ""
	return notify.Enqueue(ctx, tx, t.MerchantID, 0, id, "topup."+to, v)
}

const reasonRejected = "rejected"

// settle áp kết quả từ cổng vào giao dịch. Webhook, bộ quét và nút Đồng bộ đều gọi hàm này.
// Tìm theo cả channelID nên key của kênh này không xác nhận được giao dịch kênh khác.
func (s *Service) settle(ctx context.Context, channelID int64, r gateway.Result, source string) (out gateway.Outcome, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id, amount, paid int64
		var status, reason, currency, paidCurrency string
		err := tx.QueryRow(ctx, `SELECT id, status, failure_reason, amount, currency,
			coalesce(paid_amount,0), paid_currency FROM transactions WHERE channel_id=$1 AND ref=$2 FOR UPDATE`, channelID, r.Ref).Scan(&id, &status, &reason, &amount, &currency, &paid, &paidCurrency)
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
		return s.addEvent(ctx, tx, id, status, "paid", source, "")
	})
	if err != nil {
		return gateway.OutcomeError, err
	}
	return out, nil
}

// total hỏi lại cổng khi webhook chưa đủ để kết luận: nội dung không có chữ ký, hoặc chỉ nói về một lần chuyển khoản
// mà số tiền có thể khác tổng đã nhận.
func (s *Service) total(ctx context.Context, channelID int64, r gateway.Result) (gateway.Result, error) {
	if !r.SingleTransfer && !r.Unsigned {
		return r, nil
	}
	t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.channel_id=$1 AND t.ref=$2`, channelID, r.Ref))
	if IsCode(err, CodeNotFound) || (err == nil && (t.Status == "paid" || (!r.Unsigned && t.Status != "review" && t.Amount == r.Amount))) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	return s.ask(ctx, t, true)
}

// HandleWebhook xử lý một lần cổng gọi vào và trả lời theo chuẩn của cổng đó.
func (s *Service) HandleWebhook(ctx context.Context, channelUID string, req gateway.WebhookRequest) gateway.Reply {
	ch, err := s.channel(store.System(ctx), `uid=$1`, channelUID)
	ctx = store.Merchant(ctx, ch.MerchantID)
	if IsCode(err, CodeNotFound) || ch.closed() {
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
		if res.Reversal {
			var ref string
			if ref, out, err = s.reversalHook(ctx, ch.ID, res.ProviderTxnID); err != nil {
				s.log.Error("ghi nhận hoàn tiền hoặc khiếu nại lỗi", "ref", ref, "err", err)
			}
			res.Ref = ref
			break
		}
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
func (s *Service) QueryProvider(ctx context.Context, t Transaction) (gateway.Result, error) {
	return s.ask(ctx, t, false)
}

// ask hỏi cổng kết quả. collect cho phép ra lệnh thu khi khách đã đồng ý.
func (s *Service) ask(ctx context.Context, t Transaction, collect bool) (r gateway.Result, err error) {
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
	q := gateway.QueryRequest{Refunded: refunded, Ref: t.Ref, ProviderOrderID: t.ProviderOrderID,
		Amount: t.Amount, Currency: t.Currency, CreatedAt: t.CreatedAt, Card: t.card}
	r, err = p.Query(qctx, cfg, q)
	if c, ok := p.(gateway.Capturer); ok && err == nil && r.Ref == t.Ref && r.Approved && collect {
		// Giao dịch đã hết hạn hay thanh toán đã được trả bằng cách khác thì không thu nữa: khách chưa mất tiền.
		var open bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM transactions t JOIN payments p ON p.id=t.payment_id
			WHERE t.id=$1 AND t.status='pending' AND p.status='pending')`, t.ID).Scan(&open); err != nil || !open {
			return r, err
		}
		r, err = c.Capture(qctx, cfg, q)
	}
	if err == nil && r.Ref != t.Ref {
		err = fmt.Errorf("cổng trả kết quả của mã khác: %q", r.Ref)
	}
	return r, err
}

// sync hỏi cổng kết quả một giao dịch rồi quyết toán. Khoản đã thu thì hỏi tiếp xem có bị hoàn hay khiếu nại không.
func (s *Service) sync(ctx context.Context, t Transaction, source string) error {
	if t.Status != "paid" {
		r, err := s.ask(ctx, t, true)
		if err != nil {
			return err
		}
		if _, err = s.settle(ctx, t.ChannelID, r, source); err != nil || source == "return" {
			return err
		}
		if t, err = scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.id=$1`, t.ID)); err != nil || t.Status != "paid" {
			return err
		}
	}
	_, ok, err := s.SyncReversals(ctx, t)
	if !ok && err == nil {
		_, err = s.QueryProvider(ctx, t) // không cho chi tiết, nhưng có cổng báo ErrReversed
	}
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
