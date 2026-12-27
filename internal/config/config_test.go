package config

import (
	"encoding/base64"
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
