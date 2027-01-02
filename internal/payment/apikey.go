package payment

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Quyền của API key. Key đặt trong plugin chỉ nên có PluginScopes: lộ ra cũng không trừ được thẻ của khách.
const (
	ScopeCheckout = "checkout:create" // tạo thanh toán để khách tự trả, tính và báo đã cộng credit
	ScopeRead     = "payment:read"
	ScopeCharge   = "card:charge"    // lưu thẻ, trừ thẻ đã lưu, đặt lịch trừ thẻ
	ScopeRefund   = "payment:refund" // trả tiền lại cho khách qua cổng đã thu
)

var (
	Scopes       = []string{ScopeCheckout, ScopeRead, ScopeCharge, ScopeRefund}
	PluginScopes = []string{ScopeCheckout, ScopeRead}
)

const (
	signedPrefix = "pgs_"
	clockSkew    = 5 * time.Minute
)

type NewAPIKey struct {
	Name         string
	Scopes       []string
	Bearer       bool // gửi thẳng key trong header thay vì ký từng yêu cầu
	AllowedIPs   []string
	DailyLimits  map[string]int64 // tổng tiền trừ thẻ mỗi ngày theo tiền tệ; bắt buộc khi có ScopeCharge
	RefundLimits map[string]int64 // tổng tiền hoàn mỗi ngày theo tiền tệ; bắt buộc khi có ScopeRefund
	ValidFor     time.Duration    // 0 là không hết hạn
}

func (n *NewAPIKey) validate() error {
	if n.Name = strings.TrimSpace(n.Name); checkText("tên", n.Name, 100, true) != nil {
		return errf(CodeInvalid, "API key cần có tên, tối đa 100 ký tự")
	}
	if len(n.Scopes) == 0 {
		return errf(CodeInvalid, "API key cần ít nhất một quyền")
	}
	for _, s := range n.Scopes {
		if !slices.Contains(Scopes, s) {
			return errf(CodeInvalid, "không có quyền %q", s)
		}
	}
	for i, v := range n.AllowedIPs {
		p, err := netip.ParsePrefix(v)
		if err != nil {
			ip, err := netip.ParseAddr(v)
			if err != nil {
				return errf(CodeInvalid, "%q không phải địa chỉ IP hoặc dải CIDR", v)
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		n.AllowedIPs[i] = p.Masked().String()
	}
	for _, limits := range []map[string]int64{n.DailyLimits, n.RefundLimits} {
		for cur, v := range limits {
			if len(cur) != 3 || v <= 0 || v > maxAmount {
				return errf(CodeInvalid, "hạn mức mỗi ngày không hợp lệ")
			}
		}
	}
	if slices.Contains(n.Scopes, ScopeCharge) && len(n.DailyLimits) == 0 {
		return errf(CodeInvalid, "key được trừ thẻ phải có hạn mức mỗi ngày")
	}
	if slices.Contains(n.Scopes, ScopeRefund) && len(n.RefundLimits) == 0 {
		return errf(CodeInvalid, "key được hoàn tiền phải có hạn mức mỗi ngày")
	}
	if n.ValidFor < 0 {
		return errf(CodeInvalid, "hạn dùng không hợp lệ")
	}
	if n.AllowedIPs == nil {
		n.AllowedIPs = []string{}
	}
	return nil
}

func keyAAD(keyID string) string { return "api_key:" + keyID }

// CreateAPIKey trả key đúng một lần. Key gửi thẳng chỉ lưu bản băm; key ký phải lưu bản
// mã hoá vì máy chủ cần nó để tính lại chữ ký.
func (s *Service) CreateAPIKey(ctx context.Context, by audit.Actor, merchantID int64, n NewAPIKey) (string, error) {
	var key string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		if key, err = s.insertAPIKey(ctx, tx, merchantID, 0, n); err != nil {
			return err
		}
		how := "ký yêu cầu"
		if n.Bearer {
			how = "gửi thẳng"
		}
		return audit.Write(ctx, tx, by, merchantID, "api_key.create", n.Name, how+"; "+strings.Join(n.Scopes, ", "))
	})
	return key, err
}

func (s *Service) insertAPIKey(ctx context.Context, tx pgx.Tx, merchantID, connectionID int64, n NewAPIKey) (string, error) {
	if err := n.validate(); err != nil {
		return "", err
	}
	key := "pgk_" + rand.Text() + rand.Text()
	var keyID, enc *string
	if !n.Bearer {
		id := rand.Text()
		key = signedPrefix + id + "_" + rand.Text() + rand.Text()
		e, err := s.box.Seal(ctx, tx, merchantID, key, keyAAD(id))
		if err != nil {
			return "", err
		}
		keyID, enc = &id, &e
	}
	var expires *time.Time
	if n.ValidFor > 0 {
		t := time.Now().Add(n.ValidFor)
		expires = &t
	}
	h := sha256.Sum256([]byte(key))
	_, err := tx.Exec(ctx, `INSERT INTO api_keys (merchant_id, name, key_hash, scopes, key_id, sign_secret, allowed_ips, daily_limits, refund_limits, expires_at, connection_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,coalesce($8,'{}'::jsonb),coalesce($9,'{}'::jsonb),$10,nullif($11::bigint,0))`,
		merchantID, n.Name, h[:], n.Scopes, keyID, enc, n.AllowedIPs, n.DailyLimits, n.RefundLimits, expires, connectionID)
	return key, err
}

type APIKey struct {
	ID           int64
	Name         string
	CreatedAt    time.Time
	RevokedAt    *time.Time
	Scopes       []string
	Signed       bool
	AllowedIPs   []string
	DailyLimits  map[string]int64
	RefundLimits map[string]int64
	ExpiresAt    *time.Time
	LastUsedAt   *time.Time
}

func (k APIKey) Expired() bool { return k.ExpiresAt != nil && !time.Now().Before(*k.ExpiresAt) }

// ListAPIKeys không gồm key của website nối bằng nút Kết nối; những key đó quản lý ở trang Tích hợp.
func (s *Service) ListAPIKeys(ctx context.Context, merchantID int64) ([]APIKey, error) {
	rows, err := s.db.Query(ctx, `SELECT id, name, created_at, revoked_at, scopes, key_id IS NOT NULL, allowed_ips, daily_limits, refund_limits, expires_at, last_used_at
		FROM api_keys WHERE merchant_id=$1 AND connection_id IS NULL ORDER BY id DESC`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
}

func (s *Service) RevokeAPIKey(ctx context.Context, by audit.Actor, merchantID, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `UPDATE api_keys SET revoked_at=now() WHERE merchant_id=$1 AND id=$2 AND revoked_at IS NULL AND connection_id IS NULL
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

// Caller là danh tính lấy từ API key; mọi truy vấn của API giới hạn theo MerchantID.
type Caller struct {
	MerchantID, APIKeyID int64
	ConnectionID         int64 // khác 0: key của một website, chỉ thấy thanh toán của website đó
	Scopes               []string
}

// Require báo lỗi nếu key không có quyền scope.
func (c Caller) Require(scope string) error {
	if !slices.Contains(c.Scopes, scope) {
		return errf(CodeScope, "API key này không có quyền %s", scope)
	}
	return nil
}

// Credentials là phần xác thực của một yêu cầu API.
type Credentials struct {
	Bearer                             string
	KeyID, Timestamp, Nonce, Signature string
	Method, URI                        string // URI đúng như khách gửi, gồm cả query
	Body                               []byte
	IP                                 string
}

// SignRequest tính X-Signature. key là nguyên chuỗi pgs_… đã cấp.
func SignRequest(key, timestamp, nonce, method, uri string, body []byte) string {
	sum := sha256.Sum256(body)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(strings.Join([]string{"v1", timestamp, nonce, method, uri, hex.EncodeToString(sum[:])}, "\n")))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Service) Authenticate(ctx context.Context, cr Credentials) (c Caller, err error) {
	denied := errf(CodeUnauthorized, "API key không hợp lệ")
	var where string
	var arg any
	switch {
	case cr.KeyID != "":
		where, arg = `k.key_id=$1`, cr.KeyID
	case strings.HasPrefix(cr.Bearer, signedPrefix):
		return c, errf(CodeUnauthorized, "key này dùng để ký yêu cầu, không được gửi thẳng; nên thu hồi và tạo key khác")
	case cr.Bearer != "":
		h := sha256.Sum256([]byte(cr.Bearer))
		where, arg = `k.key_hash=$1 AND k.key_id IS NULL`, h[:]
	default:
		return c, denied
	}
	var enc *string
	var ips []string
	var stale bool
	err = s.db.QueryRow(store.System(ctx), `SELECT m.id, k.id, coalesce(k.connection_id,0), k.scopes, k.sign_secret, k.allowed_ips, coalesce(k.last_used_at < now() - interval '1 hour', true)
		FROM api_keys k JOIN merchants m ON m.id = k.merchant_id
		WHERE `+where+` AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now()) AND m.enabled`, arg).
		Scan(&c.MerchantID, &c.APIKeyID, &c.ConnectionID, &c.Scopes, &enc, &ips, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, denied
	}
	if err != nil {
		return c, err
	}
	ctx = store.Merchant(ctx, c.MerchantID)
	if enc != nil {
		if err := s.checkSignature(ctx, c, *enc, cr); err != nil {
			return Caller{}, err
		}
	}
	if len(ips) > 0 {
		ip, _ := netip.ParseAddr(cr.IP)
		if !slices.ContainsFunc(ips, func(v string) bool { p, err := netip.ParsePrefix(v); return err == nil && p.Contains(ip.Unmap()) }) {
			return Caller{}, errf(CodeIP, "API key này không được dùng từ địa chỉ %s", cr.IP)
		}
	}
	if stale {
		if _, err := s.db.Exec(ctx, `UPDATE api_keys SET last_used_at=now() WHERE id=$1`, c.APIKeyID); err != nil {
			return Caller{}, err
		}
	}
	return c, nil
}

func (s *Service) checkSignature(ctx context.Context, c Caller, enc string, cr Credentials) error {
	ts, err := strconv.ParseInt(cr.Timestamp, 10, 64)
	if err != nil {
		return errf(CodeUnauthorized, "X-Timestamp phải là số giây Unix")
	}
	if len(cr.Nonce) < 16 || len(cr.Nonce) > 64 || strings.ContainsFunc(cr.Nonce, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return errf(CodeUnauthorized, "X-Nonce phải là chuỗi ngẫu nhiên từ 16 đến 64 ký tự")
	}
	key, err := s.box.Open(ctx, s.db, c.MerchantID, enc, keyAAD(cr.KeyID))
	if err != nil {
		return fmt.Errorf("khoá ký của API key %d: %w", c.APIKeyID, err)
	}
	if !hmac.Equal([]byte(SignRequest(key, cr.Timestamp, cr.Nonce, cr.Method, cr.URI, cr.Body)), []byte(cr.Signature)) {
		return errf(CodeUnauthorized, "chữ ký không đúng")
	}
	if d := time.Since(time.Unix(ts, 0)); d > clockSkew || d < -clockSkew {
		return errf(CodeUnauthorized, "X-Timestamp lệch quá 5 phút, hãy chỉnh lại đồng hồ máy chủ")
	}
	tag, err := s.db.Exec(ctx, `INSERT INTO api_nonces (api_key_id, nonce) VALUES ($1,$2) ON CONFLICT DO NOTHING`, c.APIKeyID, cr.Nonce)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errf(CodeUnauthorized, "X-Nonce đã dùng; mỗi lần gửi, kể cả gửi lại, cần một nonce mới")
	}
	return nil
}

// Clean xoá nonce đã quá xa so với độ lệch giờ cho phép, nhật ký mở khoá cũ hơn 90 ngày và các dòng tạm khác.
func (s *Service) Clean(ctx context.Context) error {
	ctx = store.System(ctx)
	_, err := s.db.Exec(ctx, `DELETE FROM api_nonces WHERE created_at < now() - make_interval(secs => $1)`, (3 * clockSkew).Seconds())
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM key_opens WHERE created_at < now() - interval '90 days'`)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM connect_codes WHERE expires_at < now()`)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM abuse_reports WHERE created_at < now() - interval '180 days'`)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM signups WHERE used_at IS NULL AND created_at < now() - interval '7 days'`)
	}
	return err
}

// chargeLimit chặn key trừ thẻ quá hạn mức trong ngày. Khoá dòng key để các yêu cầu cùng
// lúc xếp hàng; lịch trừ thẻ tính một lần vào ngày key tạo ra nó.
func chargeLimit(ctx context.Context, tx pgx.Tx, c Caller, currency string, amount int64) error {
	if c.APIKeyID == 0 {
		return nil
	}
	var limits map[string]int64
	if err := tx.QueryRow(ctx, `SELECT daily_limits FROM api_keys WHERE id=$1 FOR NO KEY UPDATE`, c.APIKeyID).Scan(&limits); err != nil {
		return err
	}
	if limits == nil {
		return nil
	}
	y, m, d := time.Now().In(vnTime).Date()
	var used int64
	if err := tx.QueryRow(ctx, `SELECT (
		coalesce((SELECT sum(amount) FROM payments WHERE api_key_id=$1 AND card_id IS NOT NULL AND created_at >= $2 AND currency=$3 AND status <> 'failed'),0) +
		coalesce((SELECT sum(amount) FROM transactions WHERE api_key_id=$1 AND card_id IS NOT NULL AND created_at >= $2 AND currency=$3 AND status <> 'failed'),0) +
		coalesce((SELECT sum(amount * greatest(max_per_day,1)) FROM autopays WHERE api_key_id=$1 AND created_at >= $2 AND currency=$3),0))::bigint`,
		c.APIKeyID, time.Date(y, m, d, 0, 0, 0, 0, vnTime), currency).Scan(&used); err != nil {
		return err
	}
	if limit := limits[currency]; amount > limit-used {
		return errf(CodeKeyLimit, "API key này chỉ được trừ thẻ %d %s mỗi ngày, hôm nay đã dùng %d", limit, currency, used)
	}
	return nil
}
