package config

import "testing"

func TestSignup(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://a@db/x", "MASTER_KEYS": "k1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "PUBLIC_URL": "http://localhost",
		"SMTP_URL": "smtp://localhost:25", "MAIL_FROM": "gw@example.com"}
	load := func(over ...string) (Signup, error) {
		for k, v := range base {
			t.Setenv(k, v)
		}
		for i := 0; i < len(over); i += 2 {
			t.Setenv(over[i], over[i+1])
		}
		c, err := Load()
		return c.Signup, err
	}
	if s, err := load(); err != nil || s != (Signup{}) {
		t.Error("mặc định phải tắt", s, err)
	}
	if s, err := load("SIGNUP_TERMS_URL", "https://gw.example/dieu-khoan"); err != nil || s != (Signup{"https://gw.example/dieu-khoan", 20}) {
		t.Error(s, err)
	}
	if s, err := load("SIGNUP_DAILY_MAX", "3"); err != nil || s.DailyMax != 3 {
		t.Error(s, err)
	}
	for _, over := range [][]string{{"SIGNUP_DAILY_MAX", "0"}, {"SIGNUP_DAILY_MAX", "x"}, {"SIGNUP_DAILY_MAX", "3", "SMTP_URL", ""}, {"SIGNUP_TERMS_URL", "http://gw.example"}} {
		if _, err := load(over...); err == nil {
			t.Error("phải từ chối", over)
		}
	}
}
