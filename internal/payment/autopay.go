package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	TypeSchedule  = "schedule"
	TypeThreshold = "threshold"

	maxFailures = 3
	retryAfter  = 24 * time.Hour
)

// hardDeclines là các mã từ chối mà thử lại cũng vô ích: khách phải xác thực hoặc đổi thẻ.
var hardDeclines = map[string]bool{"authentication_required": true, "expired_card": true, "lost_card": true, "stolen_card": true, "pickup_card": true}

// Autopay là một quy tắc tự nạp: theo lịch, hoặc khi số dư xuống dưới ngưỡng.
type Autopay struct {
	ID           int64     `json:"-"`
	UID          string    `json:"id"`
	RequestID    string    `json:"request_id"`
	AccountRef   string    `json:"account_ref"`
	CardID       string    `json:"card_id"`
	Type         string    `json:"type"`
	Amount       int64     `json:"amount"`
	Currency     string    `json:"currency"`
	Threshold    int64     `json:"threshold,omitempty"`
	Every        string    `json:"every,omitempty"`
	StartAt      time.Time `json:"start_at"`
	MaxPerDay    int       `json:"max_per_day,omitempty"`
	Status       string    `json:"status"`
	PausedReason string    `json:"paused_reason,omitempty"`
	Failures     int       `json:"failures"`
	NextRunAt    time.Time `json:"next_run_at"`      // với loại theo ngưỡng: sớm nhất được chạy lại
	Credit       bool      `json:"credit,omitempty"` // mỗi kỳ đổi ra credit theo quy tắc lúc đó
	CreatedAt    time.Time `json:"created_at"`

	Card       Card `json:"-"`
	merchantID int64
	cardDBID   int64
	seq        int64
	running    bool
	wallet     bool
}

const autopaySelect = `SELECT a.id, a.uid, a.request_id, a.account_ref, k.uid, a.type, a.amount, a.currency, a.threshold, a.every, a.start_at,
	a.max_per_day, a.status, a.paused_reason, a.failures, a.next_run_at, a.created_at, a.merchant_id, a.card_id, a.seq, a.running,
	k.brand, k.last4, c.code, a.credit, m.wallet_enabled FROM autopays a JOIN cards k ON k.id = a.card_id JOIN channels c ON c.id = k.channel_id JOIN merchants m ON m.id = a.merchant_id `

func scanAutopay(row pgx.Row) (a Autopay, err error) {
	err = row.Scan(&a.ID, &a.UID, &a.RequestID, &a.AccountRef, &a.CardID, &a.Type, &a.Amount, &a.Currency, &a.Threshold, &a.Every, &a.StartAt,
		&a.MaxPerDay, &a.Status, &a.PausedReason, &a.Failures, &a.NextRunAt, &a.CreatedAt, &a.merchantID, &a.cardDBID, &a.seq, &a.running,
		&a.Card.Brand, &a.Card.Last4, &a.Card.Channel, &a.Credit, &a.wallet)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errf(CodeNotFound, "không có lịch tự nạp này")
	}
	return a, err
}

func (s *Service) GetAutopay(ctx context.Context, merchantID int64, uid string) (Autopay, error) {
	return scanAutopay(s.db.QueryRow(ctx, autopaySelect+`WHERE a.merchant_id=$1 AND a.uid=$2`, merchantID, uid))
}

// ListAutopays bỏ qua lịch đã huỷ; account rỗng là mọi tài khoản.
func (s *Service) ListAutopays(ctx context.Context, merchantID int64, account string) ([]Autopay, error) {
	rows, err := s.db.Query(ctx, autopaySelect+`WHERE a.merchant_id=$1 AND ($2 = '' OR a.account_ref=$2) AND a.status <> 'cancelled' ORDER BY a.id DESC LIMIT 200`, merchantID, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Autopay, error) { return scanAutopay(r) })
}

type AutopayRequest struct {
	RequestID  string     `json:"request_id"`
	AccountRef string     `json:"account_ref"`
	CardID     string     `json:"card_id"`
	Type       string     `json:"type"`
	Amount     int64      `json:"amount"`
	Threshold  int64      `json:"threshold"`
	Every      string     `json:"every"`
	StartAt    *time.Time `json:"start_at"`    // theo lịch: lần đầu; bỏ trống là ngay bây giờ
	MaxPerDay  int        `json:"max_per_day"` // theo ngưỡng: số lần trừ thẻ tối đa trong 24 giờ, mặc định 3
	Credit     bool       `json:"credit"`
}

// CreateAutopay tạo quy tắc. Cùng request_id trả lại quy tắc cũ, để gửi lặp không tạo hai lịch trừ tiền.
func (s *Service) CreateAutopay(ctx context.Context, by audit.Actor, caller Caller, r AutopayRequest) (a Autopay, created bool, err error) {
	merchantID := caller.MerchantID
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("account_ref", r.AccountRef, 100, true), checkText("card_id", r.CardID, 50, true)); err != nil {
		return a, false, errf(CodeInvalid, "%s", err.Error())
	}
	now := time.Now()
	start := now
	switch r.Type {
	case TypeSchedule:
		if r.Every != "day" && r.Every != "week" && r.Every != "month" {
			return a, false, errf(CodeInvalid, "every phải là day, week hoặc month")
		}
		if r.Threshold != 0 || r.MaxPerDay != 0 {
			return a, false, errf(CodeInvalid, "threshold và max_per_day chỉ dùng cho loại theo ngưỡng")
		}
		if r.StartAt != nil {
			start = *r.StartAt
		}
	case TypeThreshold:
		if r.Every != "" || r.StartAt != nil {
			return a, false, errf(CodeInvalid, "every và start_at chỉ dùng cho loại theo lịch")
		}
		if r.Threshold <= 0 || r.Threshold > maxAmount {
			return a, false, errf(CodeInvalid, "threshold phải là số nguyên dương")
		}
		if r.MaxPerDay == 0 {
			r.MaxPerDay = 3
		}
		if r.MaxPerDay < 1 || r.MaxPerDay > 24 {
			return a, false, errf(CodeInvalid, "max_per_day phải từ 1 đến 24")
		}
	default:
		return a, false, errf(CodeInvalid, "type phải là schedule hoặc threshold")
	}
	same := func() (Autopay, error) {
		old, err := scanAutopay(s.db.QueryRow(ctx, autopaySelect+`WHERE a.merchant_id=$1 AND a.request_id=$2`, merchantID, r.RequestID))
		if err == nil && (old.AccountRef != r.AccountRef || old.CardID != r.CardID || old.Type != r.Type || old.Amount != r.Amount || old.Threshold != r.Threshold ||
			old.Every != r.Every || old.Credit != r.Credit || old.MaxPerDay != r.MaxPerDay || (r.StartAt != nil && !old.StartAt.Equal(r.StartAt.Truncate(time.Microsecond)))) {
			return Autopay{}, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
		}
		return old, err
	}
	if a, err := same(); !IsCode(err, CodeNotFound) {
		return a, false, err
	}
	if start.Before(now.Add(-time.Minute)) || start.After(now.AddDate(1, 0, 0)) {
		return a, false, errf(CodeInvalid, "start_at phải từ bây giờ đến một năm tới")
	}
	in, err := s.Integration(ctx, merchantID)
	if err != nil {
		return a, false, err
	}
	if r.Type == TypeThreshold && !in.WalletEnabled {
		return a, false, errf(CodeFeatureOff, "dịch vụ không giữ số dư nên không tự biết khi nào chạm ngưỡng; khi khách sắp hết credit, hãy gọi POST /payments kèm card_id")
	}
	if r.Credit && in.WalletEnabled {
		return a, false, errf(CodeInvalid, "credit không dùng cùng chế độ giữ số dư")
	}
	k, err := s.GetCard(ctx, merchantID, r.CardID)
	if err != nil {
		return a, false, err
	}
	if k.AccountRef != r.AccountRef {
		return a, false, errf(CodeNotFound, "tài khoản này không có thẻ %s", r.CardID)
	}
	ch, err := s.channel(ctx, `id=$1`, k.channelID)
	if err != nil {
		return a, false, err
	}
	if r.Credit {
		if _, _, err := s.QuoteCredit(ctx, merchantID, r.Amount, ch.Currency); err != nil {
			return a, false, err
		}
	}
	if r.Amount < ch.MinAmount || r.Amount > ch.MaxAmount {
		return a, false, errf(CodeOutOfRange, "số tiền phải từ %d đến %d %s", ch.MinAmount, ch.MaxAmount, ch.Currency)
	}
	uid := "auto_" + rand.Text()
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Khoá dòng thẻ: RemoveCard chạy cùng lúc sẽ thấy và huỷ quy tắc này.
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM cards WHERE id=$1 FOR SHARE`, k.ID).Scan(&status); err != nil {
			return err
		}
		if status != CardActive {
			return errf(CodeInvalid, "thẻ chưa lưu xong hoặc đã gỡ")
		}
		if err := chargeLimit(ctx, tx, caller, ch.Currency, r.Amount*int64(max(r.MaxPerDay, 1))); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO autopays (merchant_id, card_id, uid, request_id, account_ref, currency, type, amount, threshold, every, start_at, max_per_day, credit, api_key_id, next_run_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,nullif($14::bigint,0),$11)`, merchantID, k.ID, uid, r.RequestID, r.AccountRef, ch.Currency, r.Type, r.Amount, r.Threshold, r.Every, start, r.MaxPerDay, r.Credit, caller.APIKeyID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "autopay.create", uid, fmt.Sprintf("%s, %s, %d %s", r.AccountRef, r.Type, r.Amount, ch.Currency))
	})
	switch {
	case uniqueViolation(err, "autopays_one_threshold"):
		return a, false, errf(CodeInvalid, "tài khoản này đã có quy tắc theo ngưỡng cho %s, hãy huỷ quy tắc cũ trước", ch.Currency)
	case uniqueViolation(err, "autopays_request_key"):
		a, err = same()
		return a, false, err
	case err != nil:
		return a, false, err
	}
	a, err = s.GetAutopay(ctx, merchantID, uid)
	return a, true, err
}

// SetAutopay tạm dừng ("pause"), chạy tiếp ("resume") hoặc huỷ hẳn ("cancel") một quy tắc.
// Lượt đang trừ thẻ dở vẫn được theo dõi tới khi có kết quả.
func (s *Service) SetAutopay(ctx context.Context, by audit.Actor, merchantID int64, uid, action string) (Autopay, error) {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		a, err := scanAutopay(tx.QueryRow(ctx, autopaySelect+`WHERE a.merchant_id=$1 AND a.uid=$2 FOR UPDATE OF a`, merchantID, uid))
		if err != nil {
			return err
		}
		if a.Status == "cancelled" {
			return errf(CodeInvalid, "lịch tự nạp này đã huỷ")
		}
		status, reason, next := "", "", a.NextRunAt
		switch action {
		case "pause":
			status, reason = "paused", "manual"
		case "cancel":
			status = "cancelled"
		case "resume":
			if status = "active"; a.Status == "paused" {
				next = a.next(time.Now())
			}
		default:
			return errf(CodeInvalid, "thao tác không hợp lệ")
		}
		if status == a.Status {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE autopays SET status=$2, paused_reason=$3, next_run_at=$4, failures=CASE WHEN $2='active' THEN 0 ELSE failures END WHERE id=$1`,
			a.ID, status, reason, next); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "autopay."+action, uid, "")
	})
	if err != nil {
		return Autopay{}, err
	}
	return s.GetAutopay(ctx, merchantID, uid)
}

// next là lúc chạy kế tiếp sau now. Tính từ mốc đầu nên lịch tháng ngày 31 không bị trôi;
// tháng ngắn thì lấy ngày cuối tháng. Lượt lỡ do ngừng máy không được trừ bù.
func (a Autopay) next(now time.Time) time.Time {
	if a.Type == TypeThreshold {
		return now
	}
	if a.StartAt.After(now) {
		return a.StartAt
	}
	if a.Every == "month" {
		st, n := a.StartAt.In(vnTime), now.In(vnTime)
		for i := (n.Year()-st.Year())*12 + int(n.Month()-st.Month()); ; i++ {
			first := time.Date(st.Year(), st.Month()+time.Month(i), 1, st.Hour(), st.Minute(), st.Second(), st.Nanosecond(), vnTime)
			last := first.AddDate(0, 1, -1).Day()
			if t := first.AddDate(0, 0, min(st.Day(), last)-1); t.After(now) {
				return t
			}
		}
	}
	step := 24 * time.Hour // giờ Việt Nam không có giờ mùa hè
	if a.Every == "week" {
		step *= 7
	}
	return a.StartAt.Add((now.Sub(a.StartAt)/step + 1) * step)
}

const autopayBatch = 20

// RunAutopays bắt đầu các lượt tới hạn và theo dõi các lượt đang chạy. Trả số lượt đã xử lý.
func (s *Service) RunAutopays(ctx context.Context) (int, error) {
	s.detachCards(ctx, "")
	// Tăng seq và đánh dấu đang chạy TRƯỚC khi gọi cổng: máy dừng giữa chừng thì
	// lượt này được chạy lại với cùng request_id chứ không thành một lượt mới.
	if _, err := s.db.Exec(store.System(ctx), `UPDATE autopays SET seq=seq+1, running=true, check_at=now() WHERE id IN (
		SELECT a.id FROM autopays a JOIN merchants m ON m.id = a.merchant_id AND m.enabled
		WHERE a.status='active' AND NOT a.running AND a.next_run_at <= now() AND (a.type='schedule' OR (m.wallet_enabled AND
			coalesce((SELECT balance FROM wallets w WHERE w.merchant_id=a.merchant_id AND w.account_ref=a.account_ref AND w.currency=a.currency),0) < a.threshold
			AND (SELECT count(*) FROM transactions t WHERE t.autopay_id=a.id AND t.created_at > now() - interval '24 hours') < a.max_per_day))
		ORDER BY a.next_run_at LIMIT $1 FOR UPDATE OF a SKIP LOCKED)`, autopayBatch); err != nil {
		return 0, err
	}
	rows, err := s.db.Query(store.System(ctx), `UPDATE autopays SET check_at=now() + interval '1 minute' WHERE id IN (
		SELECT id FROM autopays WHERE running AND check_at <= now() ORDER BY check_at LIMIT $1 FOR UPDATE SKIP LOCKED) RETURNING merchant_id, id`, autopayBatch)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if err != nil {
		return 0, err
	}
	for _, j := range ids {
		if ctx.Err() != nil {
			return len(ids), ctx.Err()
		}
		if err := s.runAutopay(store.Merchant(ctx, j.MerchantID), j.ID); err != nil {
			s.log.Error("lượt tự nạp lỗi, sẽ kiểm tra lại", "autopay", j.ID, "err", err)
		}
	}
	return len(ids), nil
}

func (s *Service) runAutopay(ctx context.Context, id int64) error {
	a, err := scanAutopay(s.db.QueryRow(ctx, autopaySelect+`WHERE a.id=$1`, id))
	if err != nil {
		return err
	}
	reqID := fmt.Sprintf("%s%s:%d", autopayPrefix, a.UID, a.seq)
	find := func() (Transaction, error) {
		return scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.merchant_id=$1 AND t.request_id=$2`, a.merchantID, reqID))
	}
	t, err := find()
	if IsCode(err, CodeNotFound) {
		// Chế độ giữ số dư có thể vừa được bật/tắt giữa kỳ: kỳ đã bắt đầu theo cách nào thì xong theo cách đó.
		if _, perr := s.payment(ctx, `p.merchant_id=$1 AND p.request_id=$2`, a.merchantID, reqID); perr == nil || (IsCode(perr, CodeNotFound) && !a.wallet) {
			return s.runScheduledPayment(ctx, a, reqID)
		} else if !IsCode(perr, CodeNotFound) {
			return perr
		}
		if a.Status != "active" { // bị dừng trước khi kịp trừ thẻ
			_, err := s.db.Exec(ctx, `UPDATE autopays SET running=false WHERE id=$1 AND seq=$2`, id, a.seq)
			return err
		}
		desc := "Nạp định kỳ"
		if a.Type == TypeThreshold {
			desc = "Tự nạp khi số dư thấp"
		}
		_, _, cerr := s.CreateTopup(ctx, Caller{MerchantID: a.merchantID}, TopupRequest{RequestID: reqID, AccountRef: a.AccountRef, Amount: a.Amount,
			Description: desc, CardID: a.CardID, autopayID: a.ID})
		t, err = find()
		if IsCode(err, CodeNotFound) {
			if pe, ok := errors.AsType[*Error](cerr); ok { // không tạo được giao dịch, ví dụ kênh đang tắt
				return s.finishAutopay(ctx, a, false, pe.Code)
			}
			return cerr
		}
	}
	if err != nil {
		return err
	}
	switch t.Status {
	case "pending", "review": // chưa rõ đã trừ thẻ hay chưa: không được bắt đầu lượt khác
		return nil
	case "paid":
		return s.finishAutopay(ctx, a, true, "")
	}
	reason := strings.TrimPrefix(t.FailureReason, "provider:")
	if t.Status == "expired" {
		reason = "expired"
	}
	return s.finishAutopay(ctx, a, false, reason)
}

// runScheduledPayment là một kỳ thanh toán không qua ví. Chạy lại cùng reqID không trừ thẻ thêm lần nào.
func (s *Service) runScheduledPayment(ctx context.Context, a Autopay, reqID string) error {
	p, err := s.payment(ctx, `p.merchant_id=$1 AND p.request_id=$2`, a.merchantID, reqID)
	if IsCode(err, CodeNotFound) && a.Status != "active" { // bị dừng trước khi kịp trừ thẻ
		_, err := s.db.Exec(ctx, `UPDATE autopays SET running=false WHERE id=$1 AND seq=$2`, a.ID, a.seq)
		return err
	}
	if IsCode(err, CodeNotFound) || (err == nil && p.Status == "pending") {
		r := PaymentRequest{RequestID: reqID, Amount: a.Amount, Currency: a.Currency, AccountRef: a.AccountRef, Description: "Thanh toán định kỳ", CardID: a.CardID, autopayID: a.ID}
		if a.Credit {
			r.Credit = &CreditRequest{}
		}
		p, _, err = s.CreatePayment(ctx, Caller{MerchantID: a.merchantID}, r)
		if pe, ok := errors.AsType[*Error](err); ok {
			return s.finishAutopay(ctx, a, false, pe.Code)
		}
	}
	if err != nil {
		return err
	}
	switch p.Status {
	case "pending", "review": // chưa rõ đã trừ thẻ hay chưa: không được bắt đầu kỳ khác
		return nil
	case "paid":
		return s.finishAutopay(ctx, a, true, "")
	case "expired":
		return s.finishAutopay(ctx, a, false, "expired")
	}
	return s.finishAutopay(ctx, a, false, strings.TrimPrefix(p.FailureReason, "provider:"))
}

// finishAutopay đóng một lượt và đặt lượt kế tiếp; thất bại nhiều lần thì tạm dừng và báo merchant.
func (s *Service) finishAutopay(ctx context.Context, a Autopay, paid bool, reason string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		cur, err := scanAutopay(tx.QueryRow(ctx, autopaySelect+`WHERE a.id=$1 FOR UPDATE OF a`, a.ID))
		if err != nil || !cur.running || cur.seq != a.seq {
			return err
		}
		now := time.Now()
		if paid {
			_, err := tx.Exec(ctx, `UPDATE autopays SET running=false, failures=0, next_run_at=$2 WHERE id=$1`, a.ID, cur.next(now))
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE autopays SET running=false, failures=failures+1, next_run_at=$2 WHERE id=$1`, a.ID, now.Add(retryAfter)); err != nil {
			return err
		}
		if cur.Status != "active" || (cur.Failures+1 < maxFailures && !hardDeclines[reason]) {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE autopays SET status='paused', paused_reason=$2 WHERE id=$1`, a.ID, reason); err != nil {
			return err
		}
		if cur, err = scanAutopay(tx.QueryRow(ctx, autopaySelect+`WHERE a.id=$1`, a.ID)); err != nil {
			return err
		}
		return notify.Enqueue(ctx, tx, a.merchantID, 0, 0, "autopay.paused", cur)
	})
}
