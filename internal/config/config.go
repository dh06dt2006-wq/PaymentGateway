// Package config đọc cấu hình từ biến môi trường.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

type Config struct {
	DatabaseURL string
	Keys        *secret.Keyring
	PublicURL   string
	ListenAddr  string
	EnableMock  bool
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		PublicURL:   strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		ListenAddr:  os.Getenv("LISTEN_ADDR"),
		EnableMock:  os.Getenv("ENABLE_MOCK") == "true",
	}
	if c.ListenAddr == "" {
		c.ListenAddr = ":8080"
	}
	if c.DatabaseURL == "" {
		return c, errors.New("thiếu DATABASE_URL")
	}
	var err error
	if c.Keys, err = secret.ParseKeyring(os.Getenv("MASTER_KEYS")); err != nil {
		return c, fmt.Errorf("MASTER_KEYS: %w", err)
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return c, errors.New("PUBLIC_URL phải là URL http(s) đầy đủ")
	}
	if os.Getenv("APP_ENV") == "production" {
		if c.EnableMock {
			return c, errors.New("không được bật ENABLE_MOCK ở production")
		}
		if u.Scheme != "https" {
			return c, errors.New("PUBLIC_URL phải dùng https ở production")
		}
	}
	return c, nil
}
