package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Thu phí dùng app: mua gói là tạo một khoản thanh toán bình thường ở merchant của người vận hành. Không đụng tới tiền
// mà khách trả cho merchant mua gói.

// UseBilling đặt merchant nhận phí. Rỗng là không bán gói.
func (s *Service) UseBilling(merchant string) { s.billing = merchant }

// Billing cho biết có bán gói không.
func (s *Service) Billing() bool { return s.billing != "" }

// PlanMonths là các kỳ hạn mua được.
var PlanMonths = []int{1, 3, 6, 12}

// Invoice là một lần mua gói.
type Invoice struct {
	Plan              string
	Months            int
	Amount            int64
	Currency, By      string
	CreatedAt         time.Time
	PaidAt, PaidUntil *time.Time
	Status, PayURL    string // trạng thái của khoản thanh toán
}

// PlansForSale trả các gói mua được, rẻ trước. Rỗng nếu không thu phí.
func (s *Service) PlansForSale(ctx context.Context) ([]Plan, error) {
	if s.billing == "" {
		return nil, nil
	}
	all, err := s.Plans(ctx)
	return slices.DeleteFunc(all, func(p Plan) bool { return !p.Active || p.Price == 0 }), err
}

// BuyPlan tạo khoản thanh toán tiền gói; trang để trả nằm trong Invoices.
func (s *Service) BuyPlan(ctx context.Context, by audit.Actor, merchantID int64, code string, months int, returnURL string) error {
	o, err := s.Shop(ctx, merchantID)
	if err != nil {
		return err
	}
	plans, err := s.PlansForSale(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(plans, func(p Plan) bool { return p.Code == code })
	switch {
	case i < 0 || o.Code == s.billing:
		return errf(CodeInvalid, "gói này hiện không bán")
	case !slices.Contains(PlanMonths, months):
		return errf(CodeInvalid, "chọn số tháng trong danh sách")
	case o.ClosingAt != nil:
		return errf(CodeInvalid, "cửa hàng đang đóng")
	case o.ApprovedAt == nil:
		return errf(CodeInvalid, "cửa hàng cần được duyệt trước khi mua gói")
	case o.Plan == nil:
		return errf(CodeInvalid, "cửa hàng này không có hạn mức nên không cần mua gói")
	}
	p := plans[i]
	if o.paid() && o.Plan.Code != p.Code && o.Plan.Currency != p.Currency {
		return errf(CodeInvalid, "gói đang dùng trả bằng %s, hãy chờ hết hạn rồi mua gói trả bằng %s", o.Plan.Currency, p.Currency)
	}
	all := store.System(ctx) // khoản phí nằm ở merchant khác
	sellerID, err := s.MerchantID(all, s.billing)
	if err != nil {
		return fmt.Errorf("BILLING_MERCHANT: %w", err)
	}
	pay, _, err := s.CreatePayment(all, Caller{MerchantID: sellerID}, PaymentRequest{RequestID: "goi:" + rand.Text(), Amount: p.Price * int64(months), Currency: p.Currency,
		AccountRef: o.Code, Description: fmt.Sprintf("Gói %s, %d tháng, cho %s", p.Name, months, o.Code), ReturnURL: returnURL, invoice: true})
	if _, ok := errors.AsType[*Error](err); ok { // merchant nhận phí chưa có kênh hợp với khoản này
		s.log.Error("không tạo được khoản thu phí", "err", err)
		return errf(CodeInvalid, "hiện chưa nhận được phí qua trang này, hãy báo người vận hành")
	}
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO invoices (merchant_id, plan_id, months, price, currency, payment_id, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			merchantID, p.ID, months, p.Price, p.Currency, pay.ID, by.Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "plan.buy", p.Code, fmt.Sprintf("%d tháng, %s", months, FormatMoney(pay.Amount, pay.Currency)))
	})
}

// paid: gói đang áp là gói đã trả tiền và còn hạn.
func (s Shop) paid() bool { return s.planPrice > 0 && s.Live() }

// Invoices trả các lần mua gói, mới trước. Ghi nhận luôn khoản vừa trả để người mua thấy ngay.
func (s *Service) Invoices(ctx context.Context, merchantID int64) ([]Invoice, error) {
	all := store.System(ctx) // khoản phí nằm ở merchant khác
	if _, err := s.settleInvoices(all, merchantID); err != nil {
		return nil, err
	}
	rows, _ := s.db.Query(all, `SELECT l.name, i.months, i.price*i.months, i.currency, i.created_by, i.created_at, i.paid_at, i.paid_until, p.status, p.uid
		FROM invoices i JOIN plans l ON l.id=i.plan_id JOIN payments p ON p.id=i.payment_id WHERE i.merchant_id=$1 ORDER BY i.id DESC LIMIT 50`, merchantID)
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (i Invoice, err error) {
		var uid string
		err = r.Scan(&i.Plan, &i.Months, &i.Amount, &i.Currency, &i.By, &i.CreatedAt, &i.PaidAt, &i.PaidUntil, &i.Status, &uid)
		i.PayURL = s.publicURL + "/pay/" + uid
		return i, err
	})
}

// RunBilling ghi nhận các khoản phí đã trả và nhắc gói sắp hết hạn.
func (s *Service) RunBilling(ctx context.Context) error {
	ctx = store.System(ctx)
	if _, err := s.settleInvoices(ctx, 0); err != nil {
		return err
	}
	return s.remindPlans(ctx)
}

// settleInvoices cộng thời gian cho các khoản phí đã trả xong. merchantID 0 là mọi merchant. Mỗi khoản cộng đúng một lần
// nhờ khoá dòng hoá đơn.
func (s *Service) settleInvoices(ctx context.Context, merchantID int64) (n int, err error) {
	rows, _ := s.db.Query(ctx, `SELECT i.id FROM invoices i JOIN payments p ON p.id=i.payment_id WHERE i.paid_at IS NULL AND p.status='paid' AND ($1=0 OR i.merchant_id=$1) ORDER BY i.id LIMIT 100`, merchantID)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	for _, id := range ids {
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return settleInvoice(ctx, tx, id) }); err != nil {
			return n, err
		}
		n++
	}
	return n, err
}

func settleInvoice(ctx context.Context, tx pgx.Tx, id int64) error {
	var merchantID, planID, price int64
	var months int
	var currency, plan string
	err := tx.QueryRow(ctx, `UPDATE invoices i SET paid_at=now() FROM plans l WHERE i.id=$1 AND i.paid_at IS NULL AND l.id=i.plan_id RETURNING i.merchant_id, i.plan_id, i.price, i.months, i.currency, l.name`, id).
		Scan(&merchantID, &planID, &price, &months, &currency, &plan)
	if errors.Is(err, pgx.ErrNoRows) { // tiến trình khác vừa ghi nhận
		return nil
	}
	if err != nil {
		return err
	}
	var oldID, oldPrice int64
	var oldCurrency string
	var until *time.Time
	if err := tx.QueryRow(ctx, `SELECT coalesce(m.plan_id,0), m.plan_price, m.plan_until, coalesce(l.currency,'') FROM merchants m LEFT JOIN plans l ON l.id=m.plan_id WHERE m.id=$1 FOR UPDATE OF m`, merchantID).
		Scan(&oldID, &oldPrice, &until, &oldCurrency); err != nil {
		return err
	}
	next := planUntil(time.Now(), until, oldID == planID, oldCurrency == currency, oldPrice, price, months)
	if _, err := tx.Exec(ctx, `UPDATE merchants SET plan_id=$2, plan_until=$3, plan_price=$4, plan_notice=0 WHERE id=$1`, merchantID, planID, next, price); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE invoices SET paid_until=$2 WHERE id=$1`, id, next); err != nil {
		return err
	}
	return audit.Write(ctx, tx, system, merchantID, "plan.paid", plan, "tới "+next.In(vnTime).Format("02/01/2006"))
}

// planUntil tính hạn mới. Cùng gói thì nối tiếp hạn cũ, kể cả khi trả muộn trong thời gian chờ. Đổi gói thì phần chưa
// dùng của gói cũ đổi sang thời gian của gói mới theo giá đã trả; gói được cho không thì không đổi được.
func planUntil(now time.Time, until *time.Time, same, sameCurrency bool, oldPrice, price int64, months int) time.Time {
	start := now
	if until != nil {
		left := until.Sub(now)
		switch {
		case same && left > -PlanGrace:
			start = *until
		case !same && left > 0 && sameCurrency:
			start = now.Add(time.Duration(float64(left) * float64(oldPrice) / float64(price)))
		}
	}
	return start.In(vnTime).AddDate(0, months, 0)
}

// planNotices: nhắc trước 7 ngày, trước 1 ngày, lúc hết hạn và lúc về gói miễn phí.
var planNotices = []struct{ subject, body string }{
	{"Gói %s còn 7 ngày", "Gói %s hết hạn ngày %s."},
	{"Gói %s hết hạn vào ngày mai", "Gói %s hết hạn ngày %s."},
	{"Gói %s đã hết hạn", "Gói %s đã hết hạn ngày %s. Hạn mức của gói còn giữ thêm 7 ngày."},
	{"Gói %s đã ngừng, cửa hàng về gói Miễn phí", "Gói %s đã hết hạn ngày %s và qua 7 ngày chờ. Từ giờ hạn mức theo gói Miễn phí: khoản vượt hạn mức sẽ bị từ chối. Hoàn tiền không bị ảnh hưởng."},
}

func (s *Service) remindPlans(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `SELECT m.id, m.name, l.name, m.plan_until, t.step FROM merchants m JOIN plans l ON l.id=m.plan_id, LATERAL (SELECT
				CASE WHEN m.plan_until <= now() - interval '7 days' THEN 4 WHEN m.plan_until <= now() THEN 3 WHEN m.plan_until <= now() + interval '1 day' THEN 2 WHEN m.plan_until <= now() + interval '7 days' THEN 1 ELSE 0 END step) t
			WHERE m.enabled AND m.closing_at IS NULL AND m.plan_until IS NOT NULL AND t.step > m.plan_notice ORDER BY m.id LIMIT 100 FOR UPDATE OF m SKIP LOCKED`)
		type due struct {
			ID         int64
			Shop, Plan string
			Until      time.Time
			Step       int
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
		if err != nil {
			return err
		}
		for _, d := range list {
			n := planNotices[d.Step-1]
			if _, err := tx.Exec(ctx, `INSERT INTO mails (recipient, subject, body) SELECT u.email, $2, $3 FROM merchant_users mu JOIN admin_users u ON u.id=mu.user_id WHERE mu.merchant_id=$1 AND mu.role='admin' AND u.enabled`,
				d.ID, fmt.Sprintf(n.subject, d.Plan)+" ("+d.Shop+")", fmt.Sprintf(n.body, d.Plan, d.Until.In(vnTime).Format("02/01/2006"))+"\n\nGia hạn ở trang quản trị, tab Gói."); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE merchants SET plan_notice=$2 WHERE id=$1`, d.ID, d.Step); err != nil {
				return err
			}
		}
		return nil
	})
}

// Plans trả mọi gói, rẻ trước.
func (s *Service) Plans(ctx context.Context) ([]Plan, error) {
	rows, _ := s.db.Query(ctx, `SELECT `+planCols+` FROM plans p ORDER BY p.code <> '`+PlanTrial+`', p.price, p.id`)
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Plan, error) { return scanPlan(r) })
}

// SavePlan tạo hoặc sửa một gói. Hạn mức mới áp ngay cho mọi merchant đang dùng; giá mới chỉ áp cho lần mua sau.
func (s *Service) SavePlan(ctx context.Context, by audit.Actor, p Plan) error {
	p.Name = strings.TrimSpace(p.Name)
	_, known := decimals[p.Currency]
	builtin := p.Builtin()
	switch {
	case !codePattern.MatchString(p.Code):
		return errf(CodeInvalid, "mã gói chỉ gồm chữ thường, số và dấu gạch ngang")
	case p.Name == "" || len([]rune(p.Name)) > 50 || strings.ContainsRune(p.Name, 0):
		return errf(CodeInvalid, "tên gói từ 1 đến 50 ký tự")
	case !known:
		return errf(CodeInvalid, "chưa hỗ trợ loại tiền này")
	case p.Price < 0 || p.Price > maxAmount/100 || p.MonthlyPayments < 0 || p.MonthlyPayments > 1e9:
		return errf(CodeInvalid, "giá hoặc số khoản mỗi tháng không hợp lệ")
	case builtin && p.Price != 0:
		return errf(CodeInvalid, "gói này áp tự động nên không có giá")
	case !builtin && p.Price == 0:
		return errf(CodeInvalid, "gói bán phải có giá")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (code, name, price, currency, max_amount, daily_amount, monthly_payments, active) VALUES ($1,$2,$3,$4,coalesce($5::jsonb,'{}'),coalesce($6::jsonb,'{}'),$7,$8)
			ON CONFLICT (code) DO UPDATE SET name=$2, price=$3, currency=$4, max_amount=coalesce($5::jsonb,'{}'), daily_amount=coalesce($6::jsonb,'{}'), monthly_payments=$7, active=$8`,
			p.Code, p.Name, p.Price, p.Currency, limits(p.MaxAmount), limits(p.DailyAmount), p.MonthlyPayments, p.Active); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, 0, "plan.save", p.Code, fmt.Sprintf("%s mỗi tháng, mỗi khoản %v, mỗi ngày %v, %d khoản mỗi tháng", FormatMoney(p.Price, p.Currency), p.MaxAmount, p.DailyAmount, p.MonthlyPayments))
	})
}

func limits(m map[string]int64) map[string]int64 {
	if m == nil {
		return map[string]int64{}
	}
	return m
}

// SetPlan cho người vận hành đặt gói bằng tay, ví dụ khi thu phí ngoài app. code rỗng là bỏ hạn mức; until nil là không hết hạn.
func (s *Service) SetPlan(ctx context.Context, by audit.Actor, merchantID int64, code string, until *time.Time) error {
	var planID *int64
	if code != "" {
		err := s.db.QueryRow(ctx, `SELECT id FROM plans WHERE code=$1 AND code <> '`+PlanTrial+`'`, code).Scan(&planID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeInvalid, "không có gói này")
		}
		if err != nil {
			return err
		}
	}
	detail := "không hết hạn"
	if until != nil {
		if code == "" || code == PlanFree {
			return errf(CodeInvalid, "chỉ gói có giá mới có ngày hết hạn")
		}
		detail = "tới " + until.In(vnTime).Format("02/01/2006")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE merchants SET plan_id=$2, plan_until=$3, plan_price=0, plan_notice=0 WHERE id=$1`, merchantID, planID, until); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "plan.set", code, detail)
	})
}
