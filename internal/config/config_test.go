package config

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

func TestScaleOptions(t *testing.T) {
	t.Setenv("DATABASE_URL", "x")
	t.Setenv("PUBLIC_URL", "http://localhost")
	t.Setenv("MASTER_KEYS", "k1:"+base64.StdEncoding.EncodeToString(make([]byte, 32)))
	c, err := Load()
	if err != nil || c.Role != RoleAll || !c.Role.Is(RoleWorker) || c.Limits != (Limits{30, 20, 50, 1}) {
		t.Fatal(c, err)
	}
	t.Setenv("ROLE", "worker")
	t.Setenv("REPLICAS", "3")
	t.Setenv("RATE_PER_KEY", "200")
	if c, err = Load(); err != nil || !c.Role.Is(RoleWorker) || c.Role.Is(RolePublic) || c.Role.Is(RoleAdmin) || c.Limits.PerKey != 200 || c.Limits.Replicas != 3 {
		t.Error(c, err)
	}
	for _, kv := range [][2]string{{"ROLE", "la"}, {"REPLICAS", "0"}, {"REPLICAS", "x"}, {"RATE_PER_IP", "-1"}, {"ENABLE_MOCK", "true"}} {
		t.Run(kv[0]+"="+kv[1], func(t *testing.T) {
			t.Setenv(kv[0], kv[1])
			if _, err := Load(); err == nil {
				t.Error("phải từ chối")
			}
		})
	}
}

func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(name, v string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, name)
	}
	t.Setenv("PUBLIC_URL", "http://localhost")
	t.Setenv("DATABASE_URL_FILE", put("db", "postgres://a:b@db/x?sslmode=disable\n"))
	t.Setenv("MASTER_KEYS_FILE", put("keys", "k1:"+base64.StdEncoding.EncodeToString(make([]byte, 32))+"\n"))
	t.Setenv("SMTP_URL_FILE", put("smtp", "\n"))
	c, err := Load()
	if err != nil || c.DatabaseURL != "postgres://a:b@db/x?sslmode=disable" || c.Mail != nil {
		t.Fatal(c, err)
	}
	if u, err := WithDatabase(c.DatabaseURL, "thu"); err != nil || u != "postgres://a:b@db/thu?sslmode=disable" {
		t.Error(u, err)
	}
	t.Setenv("DATABASE_URL", "x")
	if _, err := Load(); err == nil {
		t.Error("đặt cả hai thì không biết dùng cái nào")
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("MASTER_KEYS_FILE", dir+"/khong-co")
	if _, err := Load(); err == nil {
		t.Error("thiếu file phải báo")
	}
}

// S8: mỗi tiến trình chỉ được cầm phần khoá nó cần.
func TestKeysPerRole(t *testing.T) {
	master := secret.NewKeyring("k1")
	b64 := func(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }
	t.Setenv("DATABASE_URL", "x")
	t.Setenv("PUBLIC_URL", "https://pay.example")
	all := []string{"ROLE", "MASTER_KEYS", "MASTER_PUBLIC_KEY", "ADMIN_KEYS", "KMS_URL", "KMS_TOKEN", "ADMIN_URL"}
	for name, c := range map[string]struct {
		env  map[string]string
		ok   bool
		open bool
		user bool
	}{
		"một tiến trình":                     {map[string]string{"MASTER_KEYS": "k1:" + b64(1)}, true, true, true},
		"admin đúng cách":                    {map[string]string{"ROLE": "admin", "MASTER_PUBLIC_KEY": master.PublicKey(), "ADMIN_KEYS": "a1:" + b64(2), "ADMIN_URL": "https://quantri.example"}, true, false, true},
		"admin cầm khoá chính":               {map[string]string{"ROLE": "admin", "MASTER_KEYS": "k1:" + b64(1), "MASTER_PUBLIC_KEY": master.PublicKey(), "ADMIN_KEYS": "a1:" + b64(2)}, false, false, false},
		"admin thiếu khoá công khai":         {map[string]string{"ROLE": "admin", "ADMIN_KEYS": "a1:" + b64(2)}, false, false, false},
		"admin thiếu ADMIN_KEYS":             {map[string]string{"ROLE": "admin", "MASTER_PUBLIC_KEY": master.PublicKey()}, false, false, false},
		"worker":                             {map[string]string{"ROLE": "worker", "MASTER_KEYS": "k1:" + b64(1)}, true, true, false},
		"worker cầm khoá của trang quản trị": {map[string]string{"ROLE": "worker", "MASTER_KEYS": "k1:" + b64(1), "ADMIN_KEYS": "a1:" + b64(2)}, false, false, false},
		"worker dùng KMS":                    {map[string]string{"ROLE": "worker", "KMS_URL": "https://vault.example/v1/transit/keys/pgw", "KMS_TOKEN": "t"}, true, true, false},
		"admin dùng KMS":                     {map[string]string{"ROLE": "admin", "KMS_URL": "https://vault.example/v1/transit/keys/pgw", "KMS_TOKEN": "t", "ADMIN_KEYS": "a1:" + b64(2)}, true, false, true},
		"KMS thiếu token":                    {map[string]string{"ROLE": "worker", "KMS_URL": "https://vault.example/v1/transit/keys/pgw"}, false, false, false},
		"không có khoá nào":                  {map[string]string{}, false, false, false},
		"trùng id":                           {map[string]string{"MASTER_KEYS": "k1:" + b64(1), "ADMIN_KEYS": "k1:" + b64(2)}, false, false, false},
		"ADMIN_URL có đường dẫn":             {map[string]string{"MASTER_KEYS": "k1:" + b64(1), "ADMIN_URL": "https://a.example/x"}, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range all {
				t.Setenv(k, c.env[k])
			}
			got, err := Load()
			if (err == nil) != c.ok {
				t.Fatal(err)
			}
			if c.ok && (got.Box.CanOpen() != c.open || (got.UserKeys != nil) != c.user) {
				t.Error(got.Box.CanOpen(), got.UserKeys != nil)
			}
		})
	}
}
