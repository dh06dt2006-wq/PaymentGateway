package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var codePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,49}$`)

type Channel struct {
	ID, MerchantID            int64
	UID, Code, Provider, Name string
	Currency                  string
	Enabled                   bool
	MinAmount, MaxAmount      int64
	settings, secrets         map[string]string
}

type NewChannel struct {
	Code, Provider, Name, Currency string
	MinAmount, MaxAmount           int64
	Config                         map[string]string
}

func secretAAD(channelUID, field string) string { return "channel:" + channelUID + ":" + field }

func uniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && (constraint == "" || pe.ConstraintName == constraint)
}

func (s *Service) CreateMerchant(ctx context.Context, code, name string) (int64, error) {
	if !codePattern.MatchString(code) || strings.TrimSpace(name) == "" {
		return 0, errf(CodeInvalid, "merchant cần mã (a-z, 0-9, -) và tên")
	}
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO merchants (code, name) VALUES ($1,$2) RETURNING id`, code, name).Scan(&id)
	if uniqueViolation(err, "") {
		return 0, errf(CodeInvalid, "mã merchant %q đã tồn tại", code)
	}
	return id, err
}

func (s *Service) MerchantID(ctx context.Context, code string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM merchants WHERE code=$1`, code).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errf(CodeNotFound, "không có merchant %q", code)
	}
	return id, err
}

// CreateAPIKey trả key dạng rõ đúng một lần; database chỉ lưu SHA-256.
func (s *Service) CreateAPIKey(ctx context.Context, merchantID int64, name string) (string, error) {
	key := "pgk_" + rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(key))
	_, err := s.db.Exec(ctx, `INSERT INTO api_keys (merchant_id, name, key_hash) VALUES ($1,$2,$3)`, merchantID, name, h[:])
	return key, err
}

// Caller là danh tính lấy từ API key; mọi truy vấn của API giới hạn theo MerchantID.
type Caller struct{ MerchantID, APIKeyID int64 }

func (s *Service) Authenticate(ctx context.Context, key string) (Caller, bool, error) {
	h := sha256.Sum256([]byte(key))
	var c Caller
	err := s.db.QueryRow(ctx, `SELECT m.id, k.id FROM api_keys k JOIN merchants m ON m.id = k.merchant_id
		WHERE k.key_hash=$1 AND k.revoked_at IS NULL AND m.enabled`, h[:]).Scan(&c.MerchantID, &c.APIKeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

func (s *Service) CreateChannel(ctx context.Context, merchantID int64, n NewChannel) (Channel, error) {
	p, ok := s.providers[n.Provider]
	if !ok {
		return Channel{}, errf(CodeInvalid, "không hỗ trợ cổng %q", n.Provider)
	}
	info := p.Info()
	switch {
	case !codePattern.MatchString(n.Code):
		return Channel{}, errf(CodeInvalid, "mã kênh chỉ gồm a-z, 0-9 và dấu -")
	case !slices.Contains(info.Currencies, n.Currency):
		return Channel{}, errf(CodeInvalid, "cổng %s không hỗ trợ tiền tệ %q", n.Provider, n.Currency)
	case n.MinAmount <= 0 || n.MaxAmount < n.MinAmount || n.MaxAmount > maxAmount:
		return Channel{}, errf(CodeInvalid, "hạn mức không hợp lệ")
	}
	settings, secrets, err := info.SplitConfig(n.Config)
	if err != nil {
		return Channel{}, errf(CodeInvalid, "%s", err.Error())
	}
	if n.Name == "" {
		n.Name = info.Name
	}
	uid := strings.ToLower(rand.Text())
	for k, v := range secrets {
		secrets[k] = s.keys.Encrypt(v, secretAAD(uid, k))
	}
	c, err := scanChannel(s.db.QueryRow(ctx, `INSERT INTO channels
		(merchant_id, uid, code, provider, name, currency, min_amount, max_amount, settings, secrets)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+channelCols,
		merchantID, uid, n.Code, n.Provider, n.Name, n.Currency, n.MinAmount, n.MaxAmount, settings, secrets))
	if uniqueViolation(err, "") {
		return c, errf(CodeInvalid, "mã kênh %q đã tồn tại", n.Code)
	}
	return c, err
}

const channelCols = `id, merchant_id, uid, code, provider, name, currency, enabled, min_amount, max_amount, settings, secrets`

func scanChannel(row pgx.Row) (c Channel, err error) {
	err = row.Scan(&c.ID, &c.MerchantID, &c.UID, &c.Code, &c.Provider, &c.Name, &c.Currency, &c.Enabled,
		&c.MinAmount, &c.MaxAmount, &c.settings, &c.secrets)
	return c, err
}

func (s *Service) channel(ctx context.Context, where string, args ...any) (Channel, error) {
	c, err := scanChannel(s.db.QueryRow(ctx, `SELECT `+channelCols+` FROM channels WHERE `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errf(CodeNotFound, "không có kênh này")
	}
	return c, err
}

func (s *Service) ListChannels(ctx context.Context, merchantID int64) ([]Channel, error) {
	rows, err := s.db.Query(ctx, `SELECT `+channelCols+` FROM channels WHERE merchant_id=$1 AND enabled ORDER BY code`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Channel, error) { return scanChannel(r) })
}

func (s *Service) WebhookURL(c Channel) string { return s.publicURL + "/webhooks/" + c.UID }

// open trả adapter và cấu hình đã giải mã của kênh.
func (s *Service) open(c Channel) (gateway.Provider, gateway.Config, error) {
	p, ok := s.providers[c.Provider]
	if !ok {
		return nil, gateway.Config{}, fmt.Errorf("cổng %q chưa được đăng ký", c.Provider)
	}
	vals := map[string]string{}
	for k, v := range c.settings {
		vals[k] = v
	}
	for k, v := range c.secrets {
		plain, err := s.keys.Decrypt(v, secretAAD(c.UID, k))
		if err != nil {
			return nil, gateway.Config{}, fmt.Errorf("kênh %s, trường %s: %w", c.UID, k, err)
		}
		vals[k] = plain
	}
	return p, gateway.NewConfig(vals), nil
}

// RotateKeys mã hoá lại mọi bí mật bằng khoá chính đang hoạt động.
// Tất cả hoặc không gì cả: lỗi giữa chừng sẽ rollback.
func (s *Service) RotateKeys(ctx context.Context) (changed int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+channelCols+` FROM channels ORDER BY id FOR UPDATE`)
		if err != nil {
			return err
		}
		chans, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Channel, error) { return scanChannel(r) })
		if err != nil {
			return err
		}
		for _, c := range chans {
			dirty := false
			for k, v := range c.secrets {
				if s.keys.IsCurrent(v) {
					continue
				}
				plain, err := s.keys.Decrypt(v, secretAAD(c.UID, k))
				if err != nil {
					return fmt.Errorf("kênh %s, trường %s: %w", c.UID, k, err)
				}
				c.secrets[k] = s.keys.Encrypt(plain, secretAAD(c.UID, k))
				dirty = true
			}
			if !dirty {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE channels SET secrets=$2, updated_at=now() WHERE id=$1`, c.ID, c.secrets); err != nil {
				return err
			}
			changed++
		}
		return nil
	})
	return changed, err
}
