package payment

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

// CreditConfig quy đổi tiền thành credit. Số dư credit do merchant giữ; ở đây chỉ tính.
// Trùng số tiền của một gói thì lấy theo gói; còn lại tính theo tỉ lệ rồi cộng thưởng.
type CreditConfig struct {
	PerAmount int64           `json:"per_amount,omitempty"` // mỗi PerAmount tiền được Credits credit
	Credits   int64           `json:"credits,omitempty"`
	Bonuses   []CreditBonus   `json:"bonuses,omitempty"`
	Packages  []CreditPackage `json:"packages,omitempty"`
}

type CreditBonus struct {
	MinAmount int64 `json:"min_amount"`
	Percent   int64 `json:"percent"`
}

type CreditPackage struct {
	Amount  int64 `json:"amount"`
	Credits int64 `json:"credits"`
}

type CreditRule struct {
	ID        int64     `json:"-"`
	UID       string    `json:"id"`
	Currency  string    `json:"currency"`
	Unit      string    `json:"unit"`
	CreatedAt time.Time `json:"created_at"`
	CreditConfig
}

// Credit là số credit của một thanh toán.
type Credit struct {
	Amount int64  `json:"amount"`
	Unit   string `json:"unit"`
	RuleID string `json:"rule_id,omitempty"`
}

func mulDiv(a, b, c int64) int64 {
	x := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	if x.Quo(x, big.NewInt(c)); !x.IsInt64() || x.Int64() > maxAmount {
		return -1
	}
	return x.Int64()
}

// Compute trả số credit, luôn làm tròn xuống. 0 là số tiền này không đổi được credit.
func (c CreditConfig) Compute(amount int64) (int64, error) {
	for _, p := range c.Packages {
		if p.Amount == amount {
			return p.Credits, nil
		}
	}
	if c.PerAmount == 0 {
		return 0, nil
	}
	base := mulDiv(amount, c.Credits, c.PerAmount)
	percent := int64(0)
	for _, b := range c.Bonuses { // đã xếp tăng dần
		if amount >= b.MinAmount {
			percent = b.Percent
		}
	}
	if base < 0 {
		return 0, errf(CodeInvalid, "số credit quá lớn")
	}
	total := base
	if percent > 0 {
		bonus := mulDiv(base, percent, 100)
		if total += bonus; bonus < 0 || total > maxAmount {
			return 0, errf(CodeInvalid, "số credit quá lớn")
		}
	}
	return total, nil
}

func (c *CreditConfig) validate() error {
	bad := func(n int64) bool { return n <= 0 || n > maxAmount }
	if c.PerAmount != 0 || c.Credits != 0 {
		if bad(c.PerAmount) || bad(c.Credits) {
			return errf(CodeInvalid, "tỉ lệ cần cả số tiền và số credit lớn hơn 0")
		}
	} else if len(c.Packages) == 0 {
		return errf(CodeInvalid, "cần đặt tỉ lệ hoặc ít nhất một gói")
	} else if len(c.Bonuses) > 0 {
		return errf(CodeInvalid, "mức thưởng cần có tỉ lệ")
	}
	if len(c.Packages) > 50 || len(c.Bonuses) > 50 {
		return errf(CodeInvalid, "tối đa 50 gói và 50 mức thưởng")
	}
	slices.SortFunc(c.Bonuses, func(a, b CreditBonus) int { return cmp.Compare(a.MinAmount, b.MinAmount) })
	slices.SortFunc(c.Packages, func(a, b CreditPackage) int { return cmp.Compare(a.Amount, b.Amount) })
	for i, b := range c.Bonuses {
		if bad(b.MinAmount) || b.Percent < 1 || b.Percent > 1000 || (i > 0 && c.Bonuses[i-1].MinAmount == b.MinAmount) {
			return errf(CodeInvalid, "mức thưởng cần số tiền khác nhau và tỉ lệ từ 1 đến 1000%%")
		}
	}
	for i, p := range c.Packages {
		if bad(p.Amount) || bad(p.Credits) || (i > 0 && c.Packages[i-1].Amount == p.Amount) {
			return errf(CodeInvalid, "mỗi gói cần số tiền khác nhau và số credit lớn hơn 0")
		}
	}
	return nil
}

// SetCreditRule thay quy tắc đang dùng. Thanh toán đã tạo vẫn giữ số credit đã khoá.
func (s *Service) SetCreditRule(ctx context.Context, by audit.Actor, merchantID int64, currency, unit string, c CreditConfig) error {
	if unit = strings.TrimSpace(unit); checkText("đơn vị credit", unit, 30, true) != nil {
		return errf(CodeInvalid, "tên đơn vị credit cần từ 1 đến 30 ký tự")
	}
	if len(currency) != 3 {
		return errf(CodeInvalid, "tiền tệ không hợp lệ")
	}
	if err := c.validate(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := closeCreditRule(ctx, tx, merchantID, currency); err != nil {
			return err
		}
		uid := "crule_" + rand.Text()
		if _, err := tx.Exec(ctx, `INSERT INTO credit_rules (merchant_id, uid, currency, unit, config) VALUES ($1,$2,$3,$4,$5)`, merchantID, uid, currency, unit, c); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "credit_rule.set", uid, fmt.Sprintf("%s, %s: %d = %d, %d mức thưởng, %d gói", currency, unit, c.PerAmount, c.Credits, len(c.Bonuses), len(c.Packages)))
	})
}

func (s *Service) RemoveCreditRule(ctx context.Context, by audit.Actor, merchantID int64, currency string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := closeCreditRule(ctx, tx, merchantID, currency); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "credit_rule.remove", currency, "")
	})
}

// closeCreditRule khoá dòng merchant để hai lần sửa cùng lúc xếp hàng.
func closeCreditRule(ctx context.Context, tx pgx.Tx, merchantID int64, currency string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM merchants WHERE id=$1 FOR NO KEY UPDATE`, merchantID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE credit_rules SET active=false WHERE merchant_id=$1 AND currency=$2 AND active`, merchantID, currency)
	return err
}

const creditRuleSelect = `SELECT id, uid, currency, unit, created_at, config FROM credit_rules `

func scanCreditRule(row pgx.Row) (r CreditRule, err error) {
	err = row.Scan(&r.ID, &r.UID, &r.Currency, &r.Unit, &r.CreatedAt, &r.CreditConfig)
	return r, err
}

func (s *Service) CreditRules(ctx context.Context, merchantID int64) ([]CreditRule, error) {
	rows, err := s.db.Query(ctx, creditRuleSelect+`WHERE merchant_id=$1 AND active ORDER BY currency`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (CreditRule, error) { return scanCreditRule(r) })
}

// QuoteCredit tính credit theo quy tắc đang dùng.
func (s *Service) QuoteCredit(ctx context.Context, merchantID, amount int64, currency string) (Credit, int64, error) {
	if amount <= 0 || amount > maxAmount {
		return Credit{}, 0, errf(CodeInvalid, "amount phải là số nguyên dương")
	}
	r, err := scanCreditRule(s.db.QueryRow(ctx, creditRuleSelect+`WHERE merchant_id=$1 AND currency=$2 AND active`, merchantID, currency))
	if errors.Is(err, pgx.ErrNoRows) {
		return Credit{}, 0, errf(CodeInvalid, "chưa đặt quy tắc đổi credit cho %s", currency)
	}
	if err != nil {
		return Credit{}, 0, err
	}
	n, err := r.Compute(amount)
	if err == nil && n == 0 {
		err = errf(CodeInvalid, "số tiền này không đổi được credit")
	}
	return Credit{n, r.Unit, r.UID}, r.ID, err
}
