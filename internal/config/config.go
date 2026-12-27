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
	Keys        *secret.Keyring
	PublicURL   string
	ListenAddr  string
	EnableMock  bool
	Production  bool
	// AllowPrivateWebhooks cho webhook gửi tới http và mạng nội bộ.
	AllowPrivateWebhooks bool
	TrustedProxies       []netip.Prefix // reverse proxy được tin khi đọc X-Forwarded-For
	Mail                 *mail.Config   // nil: không gửi email
	Role                 Role           // phần việc của tiến trình này
	Limits               Limits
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
	for _, name := range []string{"DATABASE_URL", "MASTER_KEYS", "SMTP_URL"} {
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
		EnableMock:           os.Getenv("ENABLE_MOCK") == "true",
		Production:           os.Getenv("APP_ENV") == "production",
		AllowPrivateWebhooks: os.Getenv("WEBHOOK_ALLOW_PRIVATE") == "true",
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
	var err error
	if c.Keys, err = secret.ParseKeyring(secrets["MASTER_KEYS"]); err != nil {
		return c, fmt.Errorf("MASTER_KEYS: %w", err)
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return c, errors.New("PUBLIC_URL phải là URL http(s) đầy đủ")
	}
	if c.Production {
		if c.EnableMock {
			return c, errors.New("không được bật ENABLE_MOCK ở production")
		}
		if u.Scheme != "https" {
			return c, errors.New("PUBLIC_URL phải dùng https ở production")
		}
	}
	return c, nil
}

func ListenAddr() string {
	if v := os.Getenv("LISTEN_ADDR"); v != "" {
		return v
	}
	return ":8080"
}
