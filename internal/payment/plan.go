package payment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

// Plan là một gói dịch vụ: giá mỗi tháng và hạn mức thu hộ qua app. Hạn mức rỗng là không giới hạn; đã khai mà thiếu
// một loại tiền thì loại đó không thu được.
type Plan struct {
	ID              int64
	Code, Name      string
	Price           int64
	Currency        string
	MaxAmount       map[string]int64
	DailyAmount     map[string]int64
	MonthlyPayments int
	Active          bool
}

// Builtin: gói áp tự động, không bán.
func (p Plan) Builtin() bool { return p.Code == PlanTrial || p.Code == PlanFree }

const (
	PlanTrial = "trial" // áp cho merchant chưa duyệt
	PlanFree  = "free"  // áp khi gói đã trả tiền hết hạn

	// PlanGrace: gói hết hạn vẫn còn hiệu lực thêm chừng này, để quên trả vài ngày không làm hụt đơn của khách.
	PlanGrace = 7 * 24 * time.Hour
)

const planCols = `p.id, p.code, p.name, p.price, p.currency, p.max_amount, p.daily_amount, p.monthly_payments, p.active`

// planOf chọn gói đang áp cho merchant m; không dòng nào nghĩa là không có hạn mức.
const planOf = `plans p ON p.id = CASE WHEN m.approved_at IS NULL THEN (SELECT id FROM plans WHERE code='` + PlanTrial + `')
	WHEN m.plan_until IS NULL OR m.plan_until > now() - interval '7 days' THEN m.plan_id ELSE (SELECT id FROM plans WHERE code='` + PlanFree + `') END`

// Usage là phần đã dùng: khoản đã trả hoặc đang chờ khách trả.
type Usage struct {
	Today map[string]int64
	Month int
}

func usage(ctx context.Context, q querier, merchantID int64) (u Usage, err error) {
	y, m, d := time.Now().In(vnTime).Date()
	err = q.QueryRow(ctx, `WITH used AS (SELECT amount, currency, created_at FROM payments WHERE merchant_id=$1 AND created_at >= $3 AND status IN ('pending','paid','review'))
		SELECT (SELECT count(*) FROM used), (SELECT coalesce(jsonb_object_agg(currency, total),'{}') FROM (SELECT currency, sum(amount)::bigint total FROM used WHERE created_at >= $2 GROUP BY currency) t)`,
		merchantID, time.Date(y, m, d, 0, 0, 0, 0, vnTime), time.Date(y, m, 1, 0, 0, 0, 0, vnTime)).Scan(&u.Month, &u.Today)
	return u, err
}

// planLimit chạy ngay sau khi ghi một khoản mới, chặn nếu khoản đó làm merchant vượt hạn mức của gói. Khoá dòng merchant
// để các yêu cầu cùng lúc xếp hàng; merchant không có hạn mức thì không khoá gì.
func planLimit(ctx context.Context, tx pgx.Tx, merchantID int64, currency string, amount int64) error {
	p, err := scanPlan(tx.QueryRow(ctx, `SELECT `+planCols+` FROM merchants m JOIN `+planOf+` WHERE m.id=$1`, merchantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if limit, ok := p.MaxAmount[currency]; len(p.MaxAmount) > 0 && amount > limit {
		if !ok {
			return errf(CodePlan, "gói %s của cửa hàng chưa nhận %s", p.Name, currency)
		}
		return errf(CodePlan, "gói %s của cửa hàng chỉ nhận tối đa %s mỗi khoản", p.Name, FormatMoney(limit, currency))
	}
	if len(p.DailyAmount) == 0 && p.MonthlyPayments == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM merchants WHERE id=$1 FOR NO KEY UPDATE`, merchantID); err != nil {
		return err
	}
	u, err := usage(ctx, tx, merchantID)
	if err != nil {
		return err
	}
	if p.MonthlyPayments > 0 && u.Month > p.MonthlyPayments {
		return errf(CodePlan, "gói %s của cửa hàng chỉ nhận %d khoản mỗi tháng và đã dùng hết", p.Name, p.MonthlyPayments)
	}
	if limit := p.DailyAmount[currency]; len(p.DailyAmount) > 0 && u.Today[currency] > limit {
		return errf(CodePlan, "gói %s của cửa hàng chỉ nhận tổng cộng %s mỗi ngày, hôm nay không còn đủ cho khoản này", p.Name, FormatMoney(limit, currency))
	}
	return nil
}

func scanPlan(row pgx.Row) (p Plan, err error) {
	err = row.Scan(&p.ID, &p.Code, &p.Name, &p.Price, &p.Currency, &p.MaxAmount, &p.DailyAmount, &p.MonthlyPayments, &p.Active)
	return p, err
}

// Shop là phần của merchant mà người vận hành được thấy: ai, ở đâu, gói nào. Không có cấu hình cổng.
type Shop struct {
	ID                int64
	Code, Name        string
	Website, TermsURL string
	CreatedAt         time.Time
	ApprovedAt        *time.Time
	TermsAcceptedAt   *time.Time
	ReviewNote        string
	ReviewRequestedAt *time.Time
	PlanUntil         *time.Time
	Enabled           bool
	ClosingAt         *time.Time
	ClosedAt          *time.Time
	Plan              *Plan // gói đang áp; nil là không có hạn mức
	Usage             Usage

	planPrice int64
}

// Lapsed: gói đã qua hạn nhưng còn trong thời gian chờ.
func (s Shop) Lapsed() bool {
	return s.PlanUntil != nil && time.Now().After(*s.PlanUntil) && time.Now().Before(s.PlanUntil.Add(PlanGrace))
}

// Live: gói có ngày hết hạn và còn hạn.
func (s Shop) Live() bool { return s.PlanUntil != nil && time.Now().Before(*s.PlanUntil) }

func (s *Service) Shop(ctx context.Context, merchantID int64) (o Shop, err error) {
	err = s.db.QueryRow(ctx, `SELECT id, code, name, website, terms_url, created_at, approved_at, terms_accepted_at, review_note, review_requested_at, plan_until, enabled, plan_price, closing_at, closed_at FROM merchants WHERE id=$1`, merchantID).
		Scan(&o.ID, &o.Code, &o.Name, &o.Website, &o.TermsURL, &o.CreatedAt, &o.ApprovedAt, &o.TermsAcceptedAt, &o.ReviewNote, &o.ReviewRequestedAt, &o.PlanUntil, &o.Enabled, &o.planPrice, &o.ClosingAt, &o.ClosedAt)
	if err != nil {
		return o, err
	}
	p, err := scanPlan(s.db.QueryRow(ctx, `SELECT `+planCols+` FROM merchants m JOIN `+planOf+` WHERE m.id=$1`, merchantID))
	if err == nil {
		o.Plan = &p
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return o, err
	}
	o.Usage, err = usage(ctx, s.db, merchantID)
	return o, err
}

// RequestReview gửi lời giới thiệu để người vận hành duyệt và gỡ hạn mức của merchant mới.
func (s *Service) RequestReview(ctx context.Context, by audit.Actor, merchantID int64, note string) error {
	if note = strings.TrimSpace(note); len([]rune(note)) < 20 || len([]rune(note)) > 1000 || strings.ContainsRune(note, 0) {
		return errf(CodeInvalid, "hãy mô tả bạn bán gì, từ 20 đến 1000 ký tự")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code, name string
		err := tx.QueryRow(ctx, `UPDATE merchants SET review_note=$2, review_requested_at=now() WHERE id=$1 AND approved_at IS NULL RETURNING code, name`, merchantID, note).Scan(&code, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeInvalid, "cửa hàng đã được duyệt")
		}
		if err != nil {
			return err
		}
		if err := mailOperators(ctx, tx, "Cửa hàng xin duyệt: "+name, fmt.Sprintf("Mã: %s\n\n%s\n\nXem ở trang quản trị, mục Merchant.", code, note)); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.ask_review", code, "")
	})
}

// mailOperators báo cho mọi người vận hành nền tảng.
func mailOperators(ctx context.Context, tx pgx.Tx, subject, body string) error {
	_, err := tx.Exec(ctx, `INSERT INTO mails (recipient, subject, body) SELECT email, $1, $2 FROM admin_users WHERE is_platform_admin AND enabled`, subject, body)
	return err
}

// Approve gỡ hạn mức của merchant mới; từ đó hạn mức theo gói.
func (s *Service) Approve(ctx context.Context, by audit.Actor, merchantID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		err := tx.QueryRow(ctx, `UPDATE merchants SET approved_at=now() WHERE id=$1 AND approved_at IS NULL RETURNING code`, merchantID).Scan(&code)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeInvalid, "cửa hàng đã được duyệt")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.approve", code, "")
	})
}

// Setup cho biết merchant chưa có khoản thanh toán nào đã làm tới bước nào.
type Setup struct{ Channel, Connected bool }

func (s *Service) Setup(ctx context.Context, merchantID int64) (v Setup, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM channels WHERE merchant_id=$1 AND enabled),
		EXISTS (SELECT 1 FROM api_keys WHERE merchant_id=$1 AND revoked_at IS NULL) OR EXISTS (SELECT 1 FROM payment_links WHERE merchant_id=$1)`, merchantID).Scan(&v.Channel, &v.Connected)
	return v, err
}
