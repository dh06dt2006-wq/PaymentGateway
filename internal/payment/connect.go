package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// connectTTL là thời gian mã kết nối còn đổi được. Website đổi ngay khi người dùng quay về nên chỉ cần ngắn.
const connectTTL = 5 * time.Minute

// ConnectScopes là những quyền một website được xin. Không có quyền trừ thẻ: website là nơi dễ bị chiếm nhất.
var ConnectScopes = []string{ScopeCheckout, ScopeRead, ScopeRefund}

var (
	sitePath  = regexp.MustCompile(`^(/[A-Za-z0-9._~%-]+)*$`)
	connToken = regexp.MustCompile(`^[A-Za-z0-9_-]{16,200}$`)
	challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// ConnectRequest là những gì website xin, đọc từ URL nên không tin được cho tới khi qua Validate.
type ConnectRequest struct {
	Site, Name, Platform  string
	WebhookURL, ReturnURL string
	State, Challenge      string // Challenge = base64url(sha256(verifier)); verifier chỉ máy chủ của website biết
	Scopes                []string
}

// checkOrigin chỉ nhận https; http chỉ cho máy đang phát triển.
func checkOrigin(u *url.URL) bool {
	return u.Host != "" && u.User == nil && u.Fragment == "" && plainHost.MatchString(strings.ToLower(u.Host)) &&
		(u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")))
}

// Validate chuẩn hoá và kiểm tra. Webhook và nơi quay về buộc phải cùng tên miền với website, để người đồng ý
// chỉ cần nhìn đúng một tên miền.
func (r *ConnectRequest) Validate() error {
	u, err := url.Parse(r.Site)
	if err != nil || !checkOrigin(u) || u.RawQuery != "" || len(r.Site) > 200 || !sitePath.MatchString(strings.TrimRight(u.EscapedPath(), "/")) {
		return errf(CodeInvalid, "địa chỉ website phải có dạng https://shop.example")
	}
	r.Site = origin(u) + strings.TrimRight(u.EscapedPath(), "/")
	for _, v := range []string{r.WebhookURL, r.ReturnURL} {
		w, err := url.Parse(v)
		if err != nil || !checkOrigin(w) || origin(w) != origin(u) || len(v) > 1000 {
			return errf(CodeInvalid, "địa chỉ webhook và địa chỉ quay về phải cùng tên miền với website %s", r.Site)
		}
	}
	if r.Name = strings.TrimSpace(r.Name); r.Name == "" {
		r.Name = u.Host
	}
	if err := errors.Join(checkText("name", r.Name, 100, true), checkText("platform", r.Platform, 50, false)); err != nil {
		return errf(CodeInvalid, "%s", err.Error())
	}
	if !connToken.MatchString(r.State) || !challenge.MatchString(r.Challenge) {
		return errf(CodeInvalid, "yêu cầu kết nối thiếu state hoặc challenge hợp lệ")
	}
	slices.Sort(r.Scopes)
	r.Scopes = slices.Compact(r.Scopes)
	for _, s := range r.Scopes {
		if !slices.Contains(ConnectScopes, s) {
			return errf(CodeInvalid, "website không được xin quyền %q qua nút Kết nối", s)
		}
	}
	for _, s := range PluginScopes {
		if !slices.Contains(r.Scopes, s) {
			r.Scopes = append(r.Scopes, s)
		}
	}
	return nil
}

// Origin là tên miền website, đã qua Validate.
func (r ConnectRequest) Origin() string { u, _ := url.Parse(r.Site); return origin(u) }

// Return là địa chỉ đưa người dùng về website, kèm mã hoặc lý do.
func (r ConnectRequest) Return(key, value string) string {
	u, _ := url.Parse(r.ReturnURL)
	q := u.Query()
	q.Set(key, value)
	q.Set("state", r.State)
	u.RawQuery = q.Encode()
	return u.String()
}

// ApproveConnection ghi nhận người quản trị đã đồng ý và trả mã dùng một lần. refundLimits rỗng là không cho hoàn tiền.
func (s *Service) ApproveConnection(ctx context.Context, by audit.Actor, merchantID int64, r ConnectRequest, refundLimits map[string]int64) (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	if len(refundLimits) == 0 {
		r.Scopes = slices.DeleteFunc(r.Scopes, func(s string) bool { return s == ScopeRefund })
		refundLimits = map[string]int64{}
	} else if !slices.Contains(r.Scopes, ScopeRefund) {
		return "", errf(CodeInvalid, "website không xin quyền hoàn tiền")
	}
	if err := (&NewAPIKey{Name: r.Name, Scopes: r.Scopes, RefundLimits: refundLimits}).validate(); err != nil {
		return "", err
	}
	var full bool
	if err := s.db.QueryRow(ctx, `SELECT cardinality(return_origins) >= $2 AND NOT $3 = ANY(return_origins) FROM merchants WHERE id=$1`, merchantID, maxOrigins, r.Origin()).Scan(&full); err != nil {
		return "", err
	}
	if full {
		return "", errf(CodeInvalid, "đã khai đủ %d tên miền ở trang Tích hợp, hãy bỏ bớt trước", maxOrigins)
	}
	code := "pgc_" + rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(code))
	return code, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO connect_codes (code_hash, merchant_id, site, name, platform, webhook_url, challenge, scopes, refund_limits, created_by, user_id, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now()+make_interval(secs => $12))`, h[:], merchantID, r.Site, r.Name, r.Platform, r.WebhookURL, r.Challenge, r.Scopes, refundLimits,
			by.Name, by.UserID, connectTTL.Seconds()); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "connection.approve", r.Site, strings.Join(r.Scopes, ", "))
	})
}

// Connected là thứ website nhận được, đúng một lần.
type Connected struct {
	APIKey        string   `json:"api_key"`
	WebhookSecret string   `json:"webhook_secret"`
	Merchant      string   `json:"merchant"`
	Site          string   `json:"site"`
	Scopes        []string `json:"scopes"`
}

// Connect đổi mã lấy key. Mã bị xoá ngay lần thử đầu, kể cả khi verifier sai: ai nhặt được mã cũng không dò tiếp được.
func (s *Service) Connect(ctx context.Context, code, verifier string) (out Connected, err error) {
	h := sha256.Sum256([]byte(code))
	var merchantID int64
	var r ConnectRequest
	var by audit.Actor
	var limits map[string]int64
	var alive bool
	err = s.db.QueryRow(store.System(ctx), `DELETE FROM connect_codes WHERE code_hash=$1 RETURNING merchant_id, site, name, platform, webhook_url, challenge, scopes, refund_limits, created_by, user_id, expires_at > now()`, h[:]).
		Scan(&merchantID, &r.Site, &r.Name, &r.Platform, &r.WebhookURL, &r.Challenge, &r.Scopes, &limits, &by.Name, &by.UserID, &alive)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	sum := sha256.Sum256([]byte(verifier))
	if err != nil || !alive || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(r.Challenge)) != 1 {
		return out, errf(CodeUnauthorized, "mã kết nối sai, đã dùng hoặc hết hạn; hãy bấm Kết nối lại")
	}
	ctx = store.Merchant(ctx, merchantID)
	out = Connected{WebhookSecret: "whsec_" + rand.Text() + rand.Text(), Site: r.Site, Scopes: r.Scopes}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Quyền của người đã đồng ý có thể vừa bị gỡ.
		err := tx.QueryRow(ctx, `SELECT m.name FROM merchants m JOIN merchant_users mu ON mu.merchant_id=m.id AND mu.user_id=$2 AND mu.role='admin'
			JOIN admin_users u ON u.id=mu.user_id AND u.enabled WHERE m.id=$1 AND m.enabled FOR UPDATE OF m`, merchantID, by.UserID).Scan(&out.Merchant)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeUnauthorized, "người đồng ý kết nối không còn quyền quản trị")
		}
		if err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO connections (merchant_id, site, name, platform, webhook_url, webhook_secret, created_by) VALUES ($1,$2,$3,$4,$5,'',$6)
			ON CONFLICT (merchant_id, site) DO UPDATE SET name=$3, platform=$4, webhook_url=$5, created_by=$6, connected_at=now(), disconnected_at=NULL RETURNING id`,
			merchantID, r.Site, r.Name, r.Platform, r.WebhookURL, by.Name).Scan(&id); err != nil {
			return err
		}
		enc, err := s.box.Seal(ctx, tx, merchantID, out.WebhookSecret, notify.ConnectionAAD(id))
		if err != nil {
			return err
		}
		o := r.Origin()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`UPDATE connections SET webhook_secret=$2 WHERE id=$1`, []any{id, enc}},
			{`UPDATE api_keys SET revoked_at=now() WHERE connection_id=$1 AND revoked_at IS NULL`, []any{id}},
			{`UPDATE merchants SET return_origins=array_append(return_origins, $2) WHERE id=$1 AND NOT $2 = ANY(return_origins)`, []any{merchantID, o}},
			// Website này trước đó có thể dùng key tạo tay: khoản khách đang trả dở phải báo về khoá mới, nếu không sẽ mất tin.
			{`UPDATE payments SET connection_id=$2 WHERE merchant_id=$1 AND connection_id IS NULL AND link_id IS NULL AND autopay_id IS NULL AND starts_with(return_url, $3)`, []any{merchantID, id, r.Site + "/"}},
		} {
			if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}
		if out.APIKey, err = s.insertAPIKey(ctx, tx, merchantID, id, NewAPIKey{Name: r.Name, Scopes: r.Scopes, RefundLimits: limits}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "connection.create", r.Site, strings.Join(r.Scopes, ", "))
	})
	if err != nil {
		return Connected{}, err
	}
	return out, nil
}

// Connection là một website đang nối, hiện ở trang Tích hợp.
type Connection struct {
	ID                                    int64
	Site, Name, Platform, CreatedBy       string
	ConnectedAt                           time.Time
	Scopes                                []string
	RefundLimits                          map[string]int64
	LastUsedAt, LastDeliveredAt, FailedAt *time.Time
}

func (s *Service) Connections(ctx context.Context, merchantID int64) ([]Connection, error) {
	rows, err := s.db.Query(ctx, `SELECT c.id, c.site, c.name, c.platform, c.created_by, c.connected_at, k.scopes, k.refund_limits, k.last_used_at,
		(SELECT max(o.delivered_at) FROM outbox o WHERE o.connection_id=c.id),
		(SELECT max(o.created_at) FROM outbox o WHERE o.connection_id=c.id AND o.delivered_at IS NULL AND o.attempts >= $2)
		FROM connections c JOIN api_keys k ON k.connection_id=c.id AND k.revoked_at IS NULL WHERE c.merchant_id=$1 AND c.disconnected_at IS NULL ORDER BY c.site`, merchantID, notify.MaxAttempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Connection])
}

// Disconnect thu hồi key và ngừng gửi webhook cho website. Đơn cũ vẫn thuộc website đó nếu sau này kết nối lại.
func (s *Service) Disconnect(ctx context.Context, by audit.Actor, merchantID, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var site string
		err := tx.QueryRow(ctx, `UPDATE connections SET disconnected_at=now() WHERE merchant_id=$1 AND id=$2 AND disconnected_at IS NULL RETURNING site`, merchantID, id).Scan(&site)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "website này không còn kết nối")
		}
		if err != nil {
			return err
		}
		for _, q := range []string{`UPDATE api_keys SET revoked_at=now() WHERE connection_id=$1 AND revoked_at IS NULL`, `DELETE FROM outbox WHERE connection_id=$1 AND delivered_at IS NULL`} {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, by, merchantID, "connection.remove", site, "")
	})
}

// Owns: key của một website chỉ chạm được thanh toán của website đó.
func (s *Service) Owns(ctx context.Context, c Caller, paymentUID string) error {
	if c.ConnectionID == 0 {
		return nil
	}
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payments WHERE uid=$1 AND connection_id=$2)`, paymentUID, c.ConnectionID).Scan(&ok)
	if err == nil && !ok {
		return errf(CodeNotFound, "không có thanh toán này")
	}
	return err
}
