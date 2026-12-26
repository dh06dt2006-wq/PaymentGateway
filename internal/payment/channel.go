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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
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

func (s *Service) CreateMerchant(ctx context.Context, by audit.Actor, code, name string) (int64, error) {
	if !codePattern.MatchString(code) || strings.TrimSpace(name) == "" {
		return 0, errf(CodeInvalid, "merchant cần mã (a-z, 0-9, -) và tên")
	}
	var id int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO merchants (code, name) VALUES ($1,$2) RETURNING id`, code, name).Scan(&id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, id, "merchant.create", code, name)
	})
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
func (s *Service) CreateAPIKey(ctx context.Context, by audit.Actor, merchantID int64, name string) (string, error) {
	if name = strings.TrimSpace(name); name == "" {
		return "", errf(CodeInvalid, "API key cần có tên")
	}
	key := "pgk_" + rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(key))
	return key, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO api_keys (merchant_id, name, key_hash) VALUES ($1,$2,$3)`, merchantID, name, h[:]); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "api_key.create", name, "")
	})
}

type APIKey struct {
	ID        int64
	Name      string
	CreatedAt time.Time
	RevokedAt *time.Time
}

func (s *Service) ListAPIKeys(ctx context.Context, merchantID int64) ([]APIKey, error) {
	rows, err := s.db.Query(ctx, `SELECT id, name, created_at, revoked_at FROM api_keys WHERE merchant_id=$1 ORDER BY id DESC`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
}

func (s *Service) RevokeAPIKey(ctx context.Context, by audit.Actor, merchantID, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `UPDATE api_keys SET revoked_at=now() WHERE merchant_id=$1 AND id=$2 AND revoked_at IS NULL
			RETURNING name`, merchantID, id).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "không có API key đang hoạt động này")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "api_key.revoke", name, "")
	})
}

func (s *Service) SetMerchantEnabled(ctx context.Context, by audit.Actor, merchantID int64, on bool) error {
	action := "merchant.disable"
	if on {
		action = "merchant.enable"
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		if err := tx.QueryRow(ctx, `UPDATE merchants SET enabled=$2 WHERE id=$1 RETURNING code`, merchantID, on).Scan(&code); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, action, code, "")
	})
}

// Caller là danh tính lấy từ API key; mọi truy vấn của API giới hạn theo MerchantID.
type Caller struct {
	MerchantID, APIKeyID int64
	Wallet               bool // merchant được bật chế độ giữ số dư
}

func (s *Service) Authenticate(ctx context.Context, key string) (Caller, bool, error) {
	h := sha256.Sum256([]byte(key))
	var c Caller
	err := s.db.QueryRow(ctx, `SELECT m.id, k.id, m.wallet_enabled FROM api_keys k JOIN merchants m ON m.id = k.merchant_id
		WHERE k.key_hash=$1 AND k.revoked_at IS NULL AND m.enabled`, h[:]).Scan(&c.MerchantID, &c.APIKeyID, &c.Wallet)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

func (s *Service) CreateChannel(ctx context.Context, by audit.Actor, merchantID int64, n NewChannel) (Channel, error) {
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
	}
	if err := checkLimits(n.MinAmount, n.MaxAmount); err != nil {
		return Channel{}, err
	}
	settings, secrets, err := info.SplitConfig(n.Config, nil)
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
	var c Channel
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		c, err = scanChannel(tx.QueryRow(ctx, `INSERT INTO channels
		(merchant_id, uid, code, provider, name, currency, min_amount, max_amount, settings, secrets)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+channelCols,
			merchantID, uid, n.Code, n.Provider, n.Name, n.Currency, n.MinAmount, n.MaxAmount, settings, secrets))
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "channel.create", n.Code, n.Provider)
	})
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

func (s *Service) ListChannels(ctx context.Context, merchantID int64, all bool) ([]Channel, error) {
	rows, err := s.db.Query(ctx, `SELECT `+channelCols+` FROM channels WHERE merchant_id=$1 AND (enabled OR $2) ORDER BY code`, merchantID, all)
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
func (s *Service) RotateKeys(ctx context.Context, by audit.Actor) (changed int, err error) {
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
		n, err := notify.RotateKeys(ctx, tx, s.keys)
		if err != nil {
			return err
		}
		changed += n
		return audit.Write(ctx, tx, by, 0, "keys.rotate", "secrets", fmt.Sprintf("%d kênh và khoá webhook", changed))
	})
	return changed, err
}

func checkLimits(min, max int64) error {
	if min <= 0 || max < min || max > maxAmount {
		return errf(CodeInvalid, "hạn mức không hợp lệ: cần 0 < tối thiểu ≤ tối đa")
	}
	return nil
}

func (s *Service) GetChannel(ctx context.Context, merchantID int64, code string) (Channel, error) {
	return s.channel(ctx, `merchant_id=$1 AND code=$2`, merchantID, code)
}

// Providers trả các cổng đang hỗ trợ, theo tên.
func (s *Service) Providers() []gateway.Info {
	var out []gateway.Info
	for _, p := range s.providers {
		out = append(out, p.Info())
	}
	slices.SortFunc(out, func(a, b gateway.Info) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (s *Service) Provider(code string) (gateway.Info, bool) {
	p, ok := s.providers[code]
	if !ok {
		return gateway.Info{}, false
	}
	return p.Info(), true
}

// Setting trả giá trị trường công khai; HasSecret chỉ cho biết bí mật đã có hay chưa.
func (c Channel) Setting(key string) string { return c.settings[key] }
func (c Channel) HasSecret(key string) bool { _, ok := c.secrets[key]; return ok }

type ChannelUpdate struct {
	Name                 string
	Enabled              bool
	MinAmount, MaxAmount int64
	Config               map[string]string // bí mật để trống: giữ nguyên
}

func (s *Service) UpdateChannel(ctx context.Context, by audit.Actor, merchantID int64, code string, u ChannelUpdate) error {
	if err := checkLimits(u.MinAmount, u.MaxAmount); err != nil {
		return err
	}
	if u.Name = strings.TrimSpace(u.Name); u.Name == "" {
		return errf(CodeInvalid, "kênh cần có tên hiển thị")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		c, err := scanChannel(tx.QueryRow(ctx, `SELECT `+channelCols+` FROM channels WHERE merchant_id=$1 AND code=$2 FOR UPDATE`, merchantID, code))
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "không có kênh này")
		}
		if err != nil {
			return err
		}
		info, ok := s.Provider(c.Provider)
		if !ok {
			return errf(CodeInvalid, "cổng %q hiện không được bật trên máy chủ", c.Provider)
		}
		settings, secrets, err := info.SplitConfig(u.Config, c.secrets)
		if err != nil {
			return errf(CodeInvalid, "%s", err.Error())
		}
		var changes []string
		note := func(name string, old, new any) {
			if old != new {
				changes = append(changes, fmt.Sprintf("%s: %v → %v", name, old, new))
			}
		}
		note("tên", c.Name, u.Name)
		note("bật", c.Enabled, u.Enabled)
		note("tối thiểu", c.MinAmount, u.MinAmount)
		note("tối đa", c.MaxAmount, u.MaxAmount)
		for _, f := range info.Fields {
			if v, ok := secrets[f.Key]; ok {
				c.secrets[f.Key] = s.keys.Encrypt(v, secretAAD(c.UID, f.Key))
				changes = append(changes, f.Key+": đã thay bí mật")
			} else if !f.Secret {
				note(f.Key, c.settings[f.Key], settings[f.Key])
			}
		}
		if len(changes) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE channels SET name=$2, enabled=$3, min_amount=$4, max_amount=$5, settings=$6,
			secrets=$7, updated_at=now() WHERE id=$1`, c.ID, u.Name, u.Enabled, u.MinAmount, u.MaxAmount, settings, c.secrets); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "channel.update", code, strings.Join(changes, "; "))
	})
}
