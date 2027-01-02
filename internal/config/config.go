// Package config đọc cấu hình từ biến môi trường.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/mail"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

type Config struct {
	DatabaseURL string
	Keys        *secret.Keyring // khoá chính; nil khi tiến trình này không được giữ
	UserKeys    *secret.Keyring // mã hoá khoá xác thực hai bước; nil ở tiến trình không có trang quản trị
	Box         *secret.Box     // niêm phong và mở bí mật của merchant
	PublicURL   string
	AdminURL    string // địa chỉ trang quản trị, mặc định trùng PublicURL
	ListenAddr  string
	EnableMock  bool
	Production  bool
	// AllowPrivateWebhooks cho webhook gửi tới http và mạng nội bộ.
	AllowPrivateWebhooks bool
	TrustedProxies       []netip.Prefix // reverse proxy được tin khi đọc X-Forwarded-For
	Mail                 *mail.Config   // nil: không gửi email
	Role                 Role           // phần việc của tiến trình này
	Limits               Limits
	Signup               Signup
	Billing              string        // mã merchant nhận phí dùng app, rỗng là không thu
	MetricsToken         string        // rỗng: không mở /metrics
	ReconAt              time.Duration // giờ đối soát hằng ngày tính từ 0 giờ Việt Nam; âm là tắt
}

// Role cho phép tách một bản cài thành nhiều tiến trình để tăng tải từng phần riêng.
type Role string

const (
	RoleAll    Role = "all"    // một tiến trình làm hết
	RolePublic Role = "public" // API, trang khách và webhook từ cổng
	RoleAdmin  Role = "admin"  // trang quản trị
	RoleWorker Role = "worker" // hỏi lại cổng, gửi webhook, trừ thẻ theo lịch, đối soát hằng ngày
)

// Is cho biết tiến trình này có đảm nhận phần việc part không.
func (r Role) Is(part Role) bool { return r == RoleAll || r == part }

// Signup cho người lạ tự mở cửa hàng. TermsURL rỗng là tắt.
type Signup struct {
	TermsURL string
	DailyMax int
}

// loadSignup: SIGNUP_TERMS_URL vừa bật tính năng vừa là bản điều khoản người đăng ký phải chấp nhận, nên không thể mở
// cửa mà quên điều khoản.
func (c *Config) loadSignup() error {
	raw := os.Getenv("SIGNUP_TERMS_URL")
	if raw == "" {
		return nil
	}
	if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("SIGNUP_TERMS_URL phải là địa chỉ https của bản điều khoản")
	}
	if c.Mail == nil && c.Role.Is(RoleAdmin) {
		return errors.New("SIGNUP_TERMS_URL cần SMTP_URL để xác minh email")
	}
	c.Signup = Signup{TermsURL: raw, DailyMax: 20}
	if v := os.Getenv("SIGNUP_DAILY_MAX"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10_000 {
			return errors.New("SIGNUP_DAILY_MAX phải từ 1 đến 10000")
		}
		c.Signup.DailyMax = n
	}
	return nil
}

// Limits là số yêu cầu mỗi giây cho cả hệ thống. Mỗi bản chỉ cho qua phần của mình.
type Limits struct{ PerIP, PerKey, PerMerchant, Replicas float64 }

func (l *Limits) load() error {
	for _, v := range []struct {
		name     string
		dst      *float64
		def, max int
	}{{"RATE_PER_IP", &l.PerIP, 30, 1_000_000}, {"RATE_PER_KEY", &l.PerKey, 20, 1_000_000}, {"RATE_PER_MERCHANT", &l.PerMerchant, 50, 1_000_000}, {"REPLICAS", &l.Replicas, 1, 1000}} {
		n := v.def
		if raw := os.Getenv(v.name); raw != "" {
			var err error
			if n, err = strconv.Atoi(raw); err != nil || n < 1 || n > v.max {
				return fmt.Errorf("%s phải là số nguyên từ 1 đến %d", v.name, v.max)
			}
		}
		*v.dst = float64(n)
	}
	return nil
}

// WithDatabase đổi tên database trong URL kết nối.
func WithDatabase(raw, name string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", errors.New("DATABASE_URL phải có dạng postgres://…")
	}
	u.Path = "/" + name
	return u.String(), nil
}

// loadSecret đọc biến name, hoặc nội dung file ở name_FILE. Để trong file thì giá trị không hiện
// ra ở docker inspect hay danh sách tiến trình.
func loadSecret(name string) (string, error) {
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return os.Getenv(name), nil
	}
	if os.Getenv(name) != "" {
		return "", fmt.Errorf("chỉ đặt một trong hai: %s hoặc %s_FILE", name, name)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}

func Load() (Config, error) {
	secrets := map[string]string{}
	for _, name := range []string{"DATABASE_URL", "MASTER_KEYS", "ADMIN_KEYS", "KMS_TOKEN", "SMTP_URL", "METRICS_TOKEN"} {
		v, err := loadSecret(name)
		if err != nil {
			return Config{}, err
		}
		secrets[name] = v
	}
	c := Config{
		DatabaseURL:          secrets["DATABASE_URL"],
		PublicURL:            strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		ListenAddr:           ListenAddr(),
		Billing:              os.Getenv("BILLING_MERCHANT"),
		EnableMock:           os.Getenv("ENABLE_MOCK") == "true",
		Production:           os.Getenv("APP_ENV") == "production",
		AllowPrivateWebhooks: os.Getenv("WEBHOOK_ALLOW_PRIVATE") == "true",
	}
	if c.MetricsToken = secrets["METRICS_TOKEN"]; c.MetricsToken != "" && len(c.MetricsToken) < 16 {
		return c, errors.New("METRICS_TOKEN cần ít nhất 16 ký tự")
	}
	if c.DatabaseURL == "" {
		return c, errors.New("thiếu DATABASE_URL")
	}
	for v := range strings.SplitSeq(os.Getenv("TRUSTED_PROXIES"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return c, errors.New("TRUSTED_PROXIES phải là danh sách CIDR, ví dụ 10.0.0.0/8,127.0.0.1/32")
		}
		c.TrustedProxies = append(c.TrustedProxies, p)
	}
	switch c.Role = Role(cmp.Or(os.Getenv("ROLE"), string(RoleAll))); c.Role {
	case RoleAll, RolePublic, RoleAdmin, RoleWorker:
	default:
		return c, errors.New("ROLE phải là all, public, admin hoặc worker")
	}
	if err := c.Limits.load(); err != nil {
		return c, err
	}
	if c.EnableMock && (c.Role != RoleAll || c.Limits.Replicas != 1) {
		return c, errors.New("cổng giả lập nhớ đơn trong bộ nhớ nên chỉ dùng được với ROLE=all và REPLICAS=1")
	}
	var merr error
	if c.Mail, merr = mail.ParseURL(secrets["SMTP_URL"], os.Getenv("MAIL_FROM")); merr != nil {
		return c, merr
	}
	if err := c.loadSignup(); err != nil {
		return c, err
	}
	c.ReconAt = time.Hour
	switch v := os.Getenv("RECON_DAILY_AT"); v {
	case "":
	case "off":
		c.ReconAt = -1
	default:
		t, err := time.Parse("15:04", v)
		if err != nil {
			return c, errors.New("RECON_DAILY_AT phải có dạng HH:MM hoặc off")
		}
		c.ReconAt = time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute
	}
	if err := c.loadKeys(secrets); err != nil {
		return c, err
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return c, errors.New("PUBLIC_URL phải là URL http(s) đầy đủ")
	}
	c.AdminURL = cmp.Or(strings.TrimRight(os.Getenv("ADMIN_URL"), "/"), c.PublicURL)
	a, err := url.Parse(c.AdminURL)
	if err != nil || a.Host == "" || a.Path != "" && c.AdminURL != c.PublicURL || (a.Scheme != "http" && a.Scheme != "https") {
		return c, errors.New("ADMIN_URL phải là URL http(s) đầy đủ, không kèm đường dẫn")
	}
	if c.Production {
		if c.EnableMock {
			return c, errors.New("không được bật ENABLE_MOCK ở production")
		}
		if u.Scheme != "https" || a.Scheme != "https" {
			return c, errors.New("PUBLIC_URL và ADMIN_URL phải dùng https ở production")
		}
	}
	return c, nil
}

// loadKeys giao cho mỗi tiến trình đúng phần khoá nó cần. Trang quản trị nhập được key của cổng nhưng không
// đọc lại được, nên chiếm được trang quản trị chưa phải là lấy được key của mọi merchant.
func (c *Config) loadKeys(secrets map[string]string) (err error) {
	kms, public := os.Getenv("KMS_URL"), os.Getenv("MASTER_PUBLIC_KEY")
	if raw := secrets["MASTER_KEYS"]; raw != "" {
		if c.Role == RoleAdmin {
			return errors.New("ROLE=admin không được giữ MASTER_KEYS: thay bằng MASTER_PUBLIC_KEY (in ra bằng lệnh public-key) và ADMIN_KEYS")
		}
		if c.Keys, err = secret.ParseKeyring(raw); err != nil {
			return fmt.Errorf("MASTER_KEYS: %w", err)
		}
	}
	var w secret.Wrapper
	switch {
	case kms != "":
		token := func() (string, error) { return secrets["KMS_TOKEN"], nil }
		if path := os.Getenv("KMS_TOKEN_FILE"); path != "" {
			token = secret.TokenFile(path)
		} else if secrets["KMS_TOKEN"] == "" {
			return errors.New("KMS_URL cần đi cùng KMS_TOKEN_FILE hoặc KMS_TOKEN")
		}
		if w, err = secret.NewTransit(kms, token); err != nil {
			return fmt.Errorf("KMS_URL: %w", err)
		}
		if c.Keys != nil { // đang chuyển từ MASTER_KEYS sang KMS
			w = secret.WithOld(w, c.Keys.Wrapper())
		}
	case c.Role == RoleAdmin:
		if w, err = secret.ParsePublicKey(public); err != nil {
			return fmt.Errorf("MASTER_PUBLIC_KEY: %w", err)
		}
	case c.Keys == nil:
		return errors.New("thiếu MASTER_KEYS (hoặc KMS_URL)")
	default:
		w = c.Keys.Wrapper()
	}
	host, _ := os.Hostname()
	c.Box = secret.NewBox(w, c.Keys, string(c.Role)+"@"+host, c.Role == RoleAdmin)

	admin := secrets["ADMIN_KEYS"]
	switch {
	case c.Role == RolePublic || c.Role == RoleWorker:
		if admin != "" {
			return fmt.Errorf("ROLE=%s không cần ADMIN_KEYS, hãy bỏ đi", c.Role)
		}
	case admin != "":
		if secrets["MASTER_KEYS"] != "" { // tài khoản tạo trước khi có ADMIN_KEYS còn mã hoá bằng MASTER_KEYS
			admin += "," + secrets["MASTER_KEYS"]
		}
		if c.UserKeys, err = secret.ParseKeyring(admin); err != nil {
			return fmt.Errorf("ADMIN_KEYS (id phải khác các id trong MASTER_KEYS): %w", err)
		}
	case c.Keys != nil:
		c.UserKeys = c.Keys
	default:
		return errors.New("thiếu ADMIN_KEYS")
	}
	return nil
}

func ListenAddr() string {
	if v := os.Getenv("LISTEN_ADDR"); v != "" {
		return v
	}
	return ":8080"
}
