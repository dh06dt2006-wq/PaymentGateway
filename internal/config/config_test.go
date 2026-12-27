package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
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
