package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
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

// CreateMerchant tạo merchant và giao quyền Quản trị cho tài khoản owner. owner rỗng thì chưa ai vào được
// ngoài lệnh trên máy chủ.
func (s *Service) CreateMerchant(ctx context.Context, by audit.Actor, code, name, owner string) (id int64, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		id, err = CreateMerchantTx(ctx, tx, by, code, name)
		if err == nil && owner != "" {
			err = account.AddOwner(ctx, tx, by, id, owner)
		}
		return err
	})
	return id, err
}

// CreateMerchantTx tạo merchant trong transaction có sẵn.
func CreateMerchantTx(ctx context.Context, tx pgx.Tx, by audit.Actor, code, name string) (int64, error) {
	if !codePattern.MatchString(code) || strings.TrimSpace(name) == "" {
		return 0, errf(CodeInvalid, "merchant cần mã (a-z, 0-9, -) và tên")
	}
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO merchants (code, name) VALUES ($1,$2) RETURNING id`, code, name).Scan(&id)
	if uniqueViolation(err, "") {
		return 0, errf(CodeInvalid, "mã merchant %q đã tồn tại", code)
	}
	if err != nil {
		return 0, err
	}
	return id, audit.Write(ctx, tx, by, id, "merchant.create", code, name)
}

func (s *Service) MerchantID(ctx context.Context, code string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM merchants WHERE code=$1`, code).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errf(CodeNotFound, "không có merchant %q", code)
	}
	return id, err
}

func (s *Service) SetMerchantEnabled(ctx context.Context, by audit.Actor, merchantID int64, on bool) error {
	action := "merchant.disable"
	if on {
		action = "merchant.enable"
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		if err := tx.QueryRow(ctx, `UPDATE merchants SET enabled=$2 WHERE id=$1 AND closed_at IS NULL RETURNING code`, merchantID, on).Scan(&code); errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeInvalid, "merchant này đã đóng")
		} else if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, action, code, "")
	})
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
	var c Channel
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		for k, v := range secrets {
			if secrets[k], err = s.box.Seal(ctx, tx, merchantID, v, secretAAD(uid, k)); err != nil {
				return err
			}
		}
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

// closedUID đánh dấu kênh đã xoá key. Chữ ký kiểm bằng khoá rỗng thì ai cũng làm giả được, nên kênh này không mở nữa.
const closedUID = "closed-"

func (c Channel) closed() bool { return strings.HasPrefix(c.UID, closedUID) }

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

// HTTPS báo core được mở qua https, để đặt cookie Secure.
func (s *Service) HTTPS() bool { return strings.HasPrefix(s.publicURL, "https://") }

func (s *Service) WebhookURL(c Channel) string { return s.publicURL + "/webhooks/" + c.UID }

// open trả adapter và cấu hình đã giải mã của kênh.
func (s *Service) open(ctx context.Context, c Channel) (gateway.Provider, gateway.Config, error) {
	if c.closed() {
		return nil, gateway.Config{}, errf(CodeDisabled, "kênh đã đóng")
	}
	p, ok := s.providers[c.Provider]
	if !ok {
		return nil, gateway.Config{}, fmt.Errorf("cổng %q chưa được đăng ký", c.Provider)
	}
	vals := map[string]string{}
	for k, v := range c.settings {
		vals[k] = v
	}
	for k, v := range c.secrets {
		plain, err := s.box.Open(ctx, s.db, c.MerchantID, v, secretAAD(c.UID, k))
		if err != nil {
			return nil, gateway.Config{}, fmt.Errorf("kênh %s, trường %s: %w", c.UID, k, err)
		}
		vals[k] = plain
	}
	return p, gateway.NewConfig(vals), nil
}

// RotateKeys bọc lại khoá của mọi merchant bằng khoá chính đang hoạt động, và chuyển bí mật dạng cũ sang
// khoá riêng của từng merchant. users là khoá dùng cho xác thực hai bước, nil thì bỏ qua phần đó.
// Tất cả hoặc không gì cả: lỗi giữa chừng sẽ rollback.
func (s *Service) RotateKeys(ctx context.Context, by audit.Actor, users *secret.Keyring) (changed int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if changed, err = s.reseal(ctx, tx, 0, users, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, 0, "keys.rotate", "secrets", fmt.Sprintf("%d mục", changed))
	})
	return changed, err
}

// ReplaceMerchantKey đổi cặp khoá của một merchant và niêm phong lại mọi bí mật của họ, dùng khi nghi khoá đó bị lộ.
// Bản sao lưu lấy trước đó vẫn mở được bằng khoá cũ, nên key của cổng cũng phải đổi ở phía cổng.
func (s *Service) ReplaceMerchantKey(ctx context.Context, by audit.Actor, merchantID int64) (changed int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.box.Replace(ctx, tx, merchantID); err != nil {
			return err
		}
		if changed, err = s.reseal(ctx, tx, merchantID, nil, false); err != nil {
			return err
		}
		if err := s.box.DropRetired(ctx, tx, merchantID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "keys.replace", "secrets", fmt.Sprintf("%d mục", changed))
	})
	return changed, err
}

// VerifySecrets thử mở mọi bí mật trong database mà không sửa gì. Trả số mục còn dùng khoá cũ.
func (s *Service) VerifySecrets(ctx context.Context, users *secret.Keyring) (stale int, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		stale, err = s.reseal(ctx, tx, 0, users, true)
		return err
	})
	return stale, err
}

func (s *Service) reseal(ctx context.Context, tx pgx.Tx, merchantID int64, users *secret.Keyring, dryRun bool) (changed int, err error) {
	if merchantID == 0 {
		if changed, err = s.box.Rewrap(ctx, tx, dryRun); err != nil {
			return changed, err
		}
	}
	rows, _ := tx.Query(ctx, `SELECT `+channelCols+` FROM channels WHERE $1::bigint = 0 OR merchant_id=$1 ORDER BY id FOR UPDATE`, merchantID)
	chans, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Channel, error) { return scanChannel(r) })
	if err != nil {
		return changed, err
	}
	for _, c := range chans {
		dirty := false
		for k, v := range c.secrets {
			enc, stale, err := s.box.Reseal(ctx, tx, c.MerchantID, v, secretAAD(c.UID, k), dryRun)
			if err != nil {
				return changed, fmt.Errorf("kênh %s, trường %s: %w", c.UID, k, err)
			}
			c.secrets[k], dirty = enc, dirty || stale
		}
		if !dirty {
			continue
		}
		if changed++; dryRun {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE channels SET secrets=$2, updated_at=now() WHERE id=$1`, c.ID, c.secrets); err != nil {
			return changed, err
		}
	}
	rows, _ = tx.Query(ctx, `SELECT id, merchant_id, key_id, sign_secret FROM api_keys WHERE sign_secret IS NOT NULL AND ($1::bigint = 0 OR merchant_id=$1) ORDER BY id FOR UPDATE`, merchantID)
	type signKey struct {
		ID, MerchantID int64
		KeyID, Secret  string
	}
	sks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[signKey])
	if err != nil {
		return changed, err
	}
	for _, k := range sks {
		enc, stale, err := s.box.Reseal(ctx, tx, k.MerchantID, k.Secret, keyAAD(k.KeyID), dryRun)
		if err != nil {
			return changed, fmt.Errorf("khoá ký của API key %d: %w", k.ID, err)
		}
		if !stale {
			continue
		}
		if changed++; dryRun {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET sign_secret=$2 WHERE id=$1`, k.ID, enc); err != nil {
			return changed, err
		}
	}
	n, err := notify.Reseal(ctx, tx, s.box, merchantID, dryRun)
	if changed += n; err != nil || users == nil {
		return changed, err
	}
	n, err = account.RotateKeys(ctx, tx, users, dryRun)
	return changed + n, err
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
				if c.secrets[f.Key], err = s.box.Seal(ctx, tx, merchantID, v, secretAAD(c.UID, f.Key)); err != nil {
					return err
				}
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
