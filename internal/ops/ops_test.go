package ops

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func keys(t *testing.T, id string, b byte) *secret.Keyring {
	t.Helper()
	k, err := secret.ParseKeyring(id + ":" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCheckAndVerify(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	log := slog.New(slog.DiscardHandler)
	svc := payment.New(db, gateway.NewRegistry(mock.New("http://x")), secret.LocalBox(keys(t, "k1", 'a')), "http://x", log)
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "A", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 10, Config: map[string]string{"secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	status, body := 200, "ok"
	self := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); w.Write([]byte(body)) }))
	defer self.Close()
	find := func(s *payment.Service, name string) Result {
		t.Helper()
		for _, r := range (Checker{DB: db, Svc: s, Cfg: config.Config{Box: secret.LocalBox(keys(t, "k1", 'a')), PublicURL: self.URL, Production: true}}).Run(ctx) {
			if r.Name == name {
				return r
			}
		}
		return Result{Level: -1}
	}
	if find(svc, "Khoá chính").Level != OK || find(svc, "Địa chỉ công khai").Level != OK || find(svc, "Sao lưu").Level != Warn || find(svc, "Quản trị").Level != Warn {
		t.Error("bản cài mới")
	}
	status, body = 200, "<html>trang khác"
	if find(svc, "Địa chỉ công khai").Level != Bad {
		t.Error("tên miền trỏ nhầm chỗ")
	}
	wrong := payment.New(db, nil, secret.LocalBox(keys(t, "k1", 'b')), "http://x", log)
	if r := find(wrong, "Khoá chính"); r.Level != Bad || !strings.Contains(r.Detail, "kênh") {
		t.Error("sai khoá chính phải báo", r)
	}
	if _, err := VerifyData(ctx, db, wrong, nil); err == nil {
		t.Error("bản khôi phục không khớp khoá phải bị từ chối")
	}
	if s, err := VerifyData(ctx, db, svc, nil); err != nil || s.Merchants != 1 || s.Channels != 1 || s.Latest != nil {
		t.Error(s, err)
	}
	for ago, want := range map[time.Duration]Level{time.Hour: OK, 72 * time.Hour: Bad} {
		if err := MarkBackup(ctx, db, time.Now().Add(-ago), false); err != nil {
			t.Fatal(err)
		}
		if find(svc, "Sao lưu").Level != want {
			t.Error("sao lưu cách đây", ago)
		}
	}
	if _, err := db.Exec(ctx, `UPDATE merchants SET webhook_url='https://x.example'`); err != nil {
		t.Fatal(err)
	}
	if find(svc, "Tác vụ nền").Level != -1 {
		t.Error("chưa có tin nào chờ")
	}
	if _, err := db.Exec(ctx, `INSERT INTO outbox (merchant_id, event_id, type, payload, next_attempt_at) VALUES ($1,'e','ping','{}', now() - interval '1 hour')`, id); err != nil {
		t.Fatal(err)
	}
	if find(svc, "Tác vụ nền").Level != Bad {
		t.Error("worker không chạy phải báo")
	}
	if _, err := db.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ('migrations/9999_tuong_lai.sql')`); err != nil {
		t.Fatal(err)
	}
	if find(svc, "Cấu trúc database").Level != Bad {
		t.Error("database của bản mới hơn phải báo")
	}
}

func TestVerifySecretsKeepsData(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	log := slog.New(slog.DiscardHandler)
	old := payment.New(db, gateway.NewRegistry(mock.New("http://x")), secret.LocalBox(keys(t, "k1", 'a')), "http://x", log)
	id, err := old.CreateMerchant(ctx, audit.CLI, "a", "A", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 10, Config: map[string]string{"secret": "s"}}); err != nil {
		t.Fatal(err)
	}
	b64 := func(b byte) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))) }
	both, err := secret.ParseKeyring("k2:" + b64('b') + ",k1:" + b64('a'))
	if err != nil {
		t.Fatal(err)
	}
	svc := payment.New(db, nil, secret.LocalBox(both), "http://x", log)
	for range 2 { // kiểm tra không sửa gì nên lần hai vẫn thấy một mục cũ
		if stale, err := svc.VerifySecrets(ctx, nil); err != nil || stale != 1 {
			t.Error(stale, err)
		}
	}
	var logs int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE action='keys.rotate'`).Scan(&logs); err != nil || logs != 0 {
		t.Error("kiểm tra không được ghi nhật ký", logs, err)
	}
	if n, err := svc.RotateKeys(ctx, audit.CLI, nil); err != nil || n != 1 {
		t.Error(n, err)
	}
	if stale, err := svc.VerifySecrets(ctx, nil); err != nil || stale != 0 {
		t.Error(stale, err)
	}
}
