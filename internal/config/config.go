// Package config đọc cấu hình từ biến môi trường.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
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
	ReconAt              time.Duration  // giờ đối soát hằng ngày tính từ 0 giờ Việt Nam; âm là tắt
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL:          os.Getenv("DATABASE_URL"),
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
	var merr error
	if c.Mail, merr = mail.ParseURL(os.Getenv("SMTP_URL"), os.Getenv("MAIL_FROM")); merr != nil {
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
	if c.Keys, err = secret.ParseKeyring(os.Getenv("MASTER_KEYS")); err != nil {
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
