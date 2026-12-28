package secret_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func TestBox(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string) (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(`INSERT INTO merchants (code, name) VALUES ('a','A'), ('b','B')`)
	const a, b = 1, 2
	k1 := secret.NewKeyring("k1")
	full := secret.LocalBox(k1)

	// Trang quản trị chỉ có khoá công khai: tạo được khoá cho merchant mới, niêm phong được, không mở được.
	pub, err := secret.ParsePublicKey(k1.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	admin := secret.NewBox(pub, nil, "admin", true)
	s, err := admin.Seal(ctx, db, a, "sk_live_1", "x")
	if err != nil || strings.Contains(s, "sk_live") {
		t.Fatal(s, err)
	}
	if _, err := admin.Open(ctx, db, a, s, "x"); !errors.Is(err, secret.ErrSealed) {
		t.Error("trang quản trị không được mở", err)
	}
	if _, err := secret.NewBox(pub, nil, "admin", false).Open(ctx, db, a, s, "x"); err == nil {
		t.Error("kể cả khi bỏ cờ chặn, tiến trình không có khoá thì vẫn không mở được")
	}
	for range 3 {
		if got, err := full.Open(ctx, db, a, s, "x"); err != nil || got != "sk_live_1" {
			t.Fatal(got, err)
		}
	}
	if n := count(`SELECT count(*) FROM key_opens WHERE merchant_id=1 AND process='local'`); n != 1 {
		t.Error("mỗi lần mở lớp bọc ghi một dòng, dùng lại từ bộ nhớ thì không", n)
	}

	// Đem bí mật sang merchant khác hoặc trường khác.
	other, err := full.Seal(ctx, db, b, "của b", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := full.Open(ctx, db, b, s, "x"); err == nil {
		t.Error("merchant b mở được bí mật của a")
	}
	if _, err := full.Open(ctx, db, a, s, "y"); err == nil {
		t.Error("mở được ở trường khác")
	}
	exec(`UPDATE merchant_keys SET merchant_id=2, active=false WHERE merchant_id=1`)
	if _, err := secret.LocalBox(k1).Open(ctx, db, b, s, "x"); err == nil {
		t.Error("chuyển khoá sang merchant khác trong database thì không được mở")
	}
	exec(`UPDATE merchant_keys SET merchant_id=1, active=true WHERE NOT active`)

	// Không ghi được nhật ký thì không mở.
	exec(`ALTER TABLE key_opens RENAME TO key_opens_x`)
	if _, err := secret.LocalBox(k1).Open(ctx, db, a, s, "x"); err == nil {
		t.Error("mở khoá mà không ghi lại")
	}
	exec(`ALTER TABLE key_opens_x RENAME TO key_opens`)

	// Nhiều yêu cầu đầu tiên cùng lúc dùng chung một khoá.
	exec(`INSERT INTO merchants (code, name) VALUES ('c','C')`)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := full.Seal(ctx, db, 3, "v", "x"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := count(`SELECT count(*) FROM merchant_keys WHERE merchant_id=3`); n != 1 {
		t.Error("số khoá", n)
	}

	// Chuyển sang KMS: bọc lại rồi bỏ MASTER_KEYS.
	kms := fakeKMS(t)
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte("full\n"), 0o600)
	tr, err := secret.NewTransit(kms+"/v1/transit/keys/pgw", secret.TokenFile(token))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := secret.NewBox(secret.WithOld(tr, k1.Wrapper()), k1, "cli", false).Rewrap(ctx, db, false); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	only := secret.NewBox(tr, nil, "worker", false)
	if got, err := only.Open(ctx, db, b, other, "x"); err != nil || got != "của b" {
		t.Fatal(got, err)
	}
	if _, err := secret.LocalBox(k1).Open(ctx, db, b, other, "x"); err == nil {
		t.Error("MASTER_KEYS cũ phải hết tác dụng")
	}
	os.WriteFile(token, []byte("seal-only"), 0o600) // token chỉ có quyền mã hoá
	fresh := secret.NewBox(tr, nil, "admin", false)
	if _, err := fresh.Open(ctx, db, b, other, "x"); err == nil || !strings.Contains(err.Error(), "KMS từ chối") {
		t.Error(err)
	}
	exec(`INSERT INTO merchants (code, name) VALUES ('d','D')`)
	if _, err := fresh.Seal(ctx, db, 4, "v", "x"); err != nil {
		t.Error("token chỉ mã hoá vẫn tạo được khoá cho merchant mới", err)
	}
}

func TestTransitAddress(t *testing.T) {
	for _, u := range []string{"", "http://vault.example/v1/transit/keys/a", "https://u:p@vault.example/v1/transit/keys/a", "https://vault.example/v1/transit", "https://vault.example/v1/transit/keys/a/b"} {
		if _, err := secret.NewTransit(u, nil); err == nil {
			t.Error("phải từ chối", u)
		}
	}
}

// fakeKMS bắt chước transit engine của Vault, gồm cả việc bắt đúng associated_data.
func fakeKMS(t *testing.T) string {
	k := secret.NewKeyring("vault")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		out := map[string]any{"key_version": 1}
		token := r.Header.Get("X-Vault-Token")
		switch {
		case r.URL.Path == "/v1/transit/encrypt/pgw" && (token == "full" || token == "seal-only"):
			out["ciphertext"] = "vault:v1:" + base64.StdEncoding.EncodeToString([]byte(k.Encrypt(in["plaintext"], in["associated_data"])))
		case r.URL.Path == "/v1/transit/decrypt/pgw" && token == "full":
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(in["ciphertext"], "vault:v1:"))
			p, err := k.Decrypt(string(raw), in["associated_data"])
			if err != nil {
				w.WriteHeader(400)
				return
			}
			out["plaintext"] = p
		default:
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
