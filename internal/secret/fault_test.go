package secret

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

var errDown = errors.New("sập")

// wrapper làm hỏng từng nửa việc của lớp bọc khoá.
type wrapper struct {
	Wrapper
	wrap, unwrap error
	raw          []byte // khác nil: trả thứ này thay cho khoá thật
	stale        bool
}

func (w *wrapper) Current(s string) bool { return !w.stale && w.Wrapper.Current(s) }
func (w *wrapper) Wrap(ctx context.Context, plain []byte, aad string) (string, error) {
	if w.wrap != nil {
		return "", w.wrap
	}
	return w.Wrapper.Wrap(ctx, plain, aad)
}
func (w *wrapper) Unwrap(ctx context.Context, s, aad string) ([]byte, error) {
	if w.unwrap != nil || w.raw != nil {
		return w.raw, w.unwrap
	}
	return w.Wrapper.Unwrap(ctx, s, aad)
}

func TestBoxFaults(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO merchants (code, name) VALUES ('a','A'), ('b','B'), ('c','C')`)
	k := ring(t, "k1:"+key('a'))
	w := &wrapper{Wrapper: k.Wrapper()}
	b := NewBox(w, k, "test", false)
	if !b.CanOpen() {
		t.Error("phải mở được")
	}
	refused := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, muốn %q", err, want)
		}
	}

	w.wrap = errDown
	_, err := b.Seal(ctx, db, 1, "v", "x")
	refused(err, "bọc khoá của merchant 1")
	w.wrap = nil
	var s string
	testdb.Retry(t, ctx, func(ctx context.Context) (err error) { s, err = b.Seal(ctx, db, 1, "v", "x"); return err })
	testdb.Retry(t, ctx, func(ctx context.Context) error {
		clear(b.cache)
		if got, err := b.Open(ctx, db, 1, s, "x"); err != nil || got != "v" {
			return errors.Join(err, errors.New("mở sai"))
		}
		return nil
	})
	testdb.Retry(t, ctx, func(ctx context.Context) error {
		if _, changed, err := b.Reseal(ctx, db, 1, s, "x", false); err != nil || changed {
			return errors.Join(err, errors.New("đang dùng đúng khoá, không phải làm gì"))
		}
		return nil
	})

	// Khoá nhớ quá hạn thì bị bỏ khi có khoá khác vào.
	b.cache[99] = openKey{until: time.Now().Add(-time.Second)}
	other, err := b.Seal(ctx, db, 2, "v2", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(ctx, db, 2, other, "x"); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.cache[99]; ok {
		t.Error("khoá quá hạn còn trong bộ nhớ")
	}

	// Đổi khoá của merchant: bí mật cũ được niêm phong lại, rồi khoá cũ bị xoá hẳn.
	testdb.Retry(t, ctx, func(ctx context.Context) error { return b.Replace(ctx, db, 1) })
	if _, changed, err := b.Reseal(ctx, db, 1, s, "x", true); err != nil || !changed {
		t.Error("phải báo là còn dùng khoá cũ", err)
	}
	again, changed, err := b.Reseal(ctx, db, 1, s, "x", false)
	if err != nil || !changed || again == s {
		t.Error(err)
	}
	testdb.Retry(t, ctx, func(ctx context.Context) error { return b.DropRetired(ctx, db, 1) })
	clear(b.cache)
	_, err = b.Open(ctx, db, 1, s, "x")
	refused(err, "không có khoá số")
	if got, err := b.Open(ctx, db, 1, again, "x"); err != nil || got != "v" {
		t.Error(got, err)
	}

	// Bí mật dạng cũ, trước khi mỗi merchant có khoá riêng.
	legacy := k.Encrypt("cũ", "x")
	if got, err := b.Open(ctx, db, 1, legacy, "x"); err != nil || got != "cũ" {
		t.Error(got, err)
	}
	if out, changed, err := b.Reseal(ctx, db, 1, legacy, "x", false); err != nil || !changed || !strings.HasPrefix(out, boxVersion) {
		t.Error(out, err)
	}
	_, err = NewBox(w, nil, "test", false).Open(ctx, db, 1, legacy, "x")
	refused(err, "rotate-keys")
	for _, bad := range []string{"", "x:1:AAAA", boxVersion + ":1", boxVersion + ":một:AAAA", boxVersion + ":1:???"} {
		_, err := b.Open(ctx, db, 1, bad, "x")
		refused(err, "sai định dạng")
		if out, changed, err := b.Reseal(ctx, db, 1, bad, "x", false); err == nil || changed || out != bad {
			t.Error("không đọc được thì giữ nguyên", out)
		}
	}

	// Đổi khoá bọc.
	if n, err := b.Rewrap(ctx, db, false); n != 0 || err != nil {
		t.Error(n, err)
	}
	w.stale = true
	if n, err := b.Rewrap(ctx, db, true); n != 2 || err != nil {
		t.Error("kiểm tra chỉ đếm", n, err)
	}
	testdb.Retry(t, ctx, func(ctx context.Context) error { _, err := b.Rewrap(ctx, db, false); return err })
	w.wrap = errDown
	_, err = b.Rewrap(ctx, db, false)
	refused(err, "sập")
	w.unwrap = errDown
	_, err = b.Rewrap(ctx, db, false)
	refused(err, "mở khoá của merchant")
	clear(b.cache)
	_, err = b.Open(ctx, db, 1, again, "x")
	refused(err, "mở khoá của merchant 1")
	w.unwrap, w.raw = nil, []byte("ngắn")
	if _, err = b.Open(ctx, db, 1, again, "x"); err == nil {
		t.Error("khoá sai độ dài")
	}

	testdb.Retry(t, ctx, func(ctx context.Context) error {
		if o, err := Openings(ctx, db, 1); err != nil || len(o) != 1 || o[0].Process != "test" {
			return errors.Join(err, errors.New("thiếu nhật ký mở khoá"))
		}
		return nil
	})

	// Khoá công khai trong database bị sửa: không niêm phong bằng thứ không ai mở lại được.
	for _, pub := range [][]byte{{1, 2, 3}, make([]byte, 32)} {
		exec(`UPDATE merchant_keys SET public_key=$1 WHERE merchant_id=1`, pub)
		if s, err := b.Seal(ctx, db, 1, "v", "x"); err == nil {
			t.Error("niêm phong bằng khoá hỏng", s)
		}
	}
}

func TestLocalWrapper(t *testing.T) {
	t.Parallel()
	w := ring(t, "k1:"+key('a')).Wrapper()
	s, err := w.Wrap(t.Context(), []byte("khoá"), "x")
	if err != nil || !w.Current(s) {
		t.Fatal(s, err)
	}
	if got, err := w.Unwrap(t.Context(), s, "x"); err != nil || string(got) != "khoá" {
		t.Error(got, err)
	}
	for name, bad := range map[string]string{"cách bọc khác": "kms1:x", "khoá chính lạ": "m1:k9:AAAA", "không phải base64": "m1:k1:???", "nội dung khác": "m1:k1:AAAA"} {
		if _, err := w.Unwrap(t.Context(), bad, "x"); err == nil {
			t.Error(name)
		}
	}
	for _, bad := range []string{"", "k1", ":AAAA", "k1:???", "k1:AAAA"} {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Error("phải từ chối", bad)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("phép mật mã hỏng thì phải dừng")
		}
	}()
	gcm([]byte("ngắn"))
}

func TestTransitFaults(t *testing.T) {
	t.Parallel()
	var reply atomic.Pointer[http.HandlerFunc]
	answer := func(h http.HandlerFunc) { reply.Store(&h) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "t" {
			t.Error("thiếu token")
		}
		(*reply.Load())(w, r)
	}))
	defer srv.Close()
	w, err := NewTransit(srv.URL+"/v1/transit/keys/pgw", StaticToken("t"))
	if err != nil {
		t.Fatal(err)
	}
	for want, h := range map[string]http.HandlerFunc{
		"KMS trả HTTP 302":    http.RedirectHandler("/khac", 302).ServeHTTP, // token không được đi theo sang chỗ khác
		"KMS trả HTTP 500":    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nội dung mật", 500) },
		"không đọc được":      func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>") },
		"không trả bản mã":    func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"data":{"ciphertext":1}}`) },
		"không gọi được KMS:": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		answer(h)
		if _, err := w.Wrap(t.Context(), []byte("v"), "x"); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "mật") {
			t.Error(err, "muốn", want)
		}
	}
	if _, err := w.Unwrap(t.Context(), "m1:k1:AAAA", "x"); err == nil || !strings.Contains(err.Error(), "rotate-keys") {
		t.Error(err)
	}
	answer(func(http.ResponseWriter, *http.Request) { t.Error("không có token thì không được gọi") })
	w, _ = NewTransit(srv.URL+"/v1/transit/keys/pgw", TokenFile(filepath.Join(t.TempDir(), "khong-co")))
	if _, err := w.Wrap(t.Context(), []byte("v"), "x"); err == nil || !strings.Contains(err.Error(), "KMS_TOKEN") {
		t.Error(err)
	}
	// Đang chuyển: khoá bọc kiểu cũ mở bằng khoá cũ, kiểu mới hỏi KMS.
	old := ring(t, "k1:"+key('a')).Wrapper()
	s, _ := old.Wrap(t.Context(), []byte("v"), "x")
	answer(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":{"plaintext":"`+base64.StdEncoding.EncodeToString([]byte("từ kms"))+`"}}`)
	})
	w, _ = NewTransit(srv.URL+"/v1/transit/keys/pgw", StaticToken("t"))
	for s, want := range map[string]string{s: "v", "kms1:vault:v1:x": "từ kms"} {
		if got, err := WithOld(w, old).Unwrap(t.Context(), s, "x"); err != nil || string(got) != want {
			t.Error(string(got), err)
		}
	}
}

// broken nhận n byte rồi hỏng, như đĩa đầy.
type broken struct{ n int }

func (w *broken) Write(p []byte) (int, error) {
	if w.n -= len(p); w.n < 0 {
		return 0, errDown
	}
	return len(p), nil
}

func TestBackupFaults(t *testing.T) {
	t.Parallel()
	k := ring(t, "k1:"+key('a'))
	plain := bytes.Repeat([]byte{7}, 3*backupChunk)
	var good bytes.Buffer
	if err := k.SealBackup(&good, bytes.NewReader(plain), "v1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if info, err := ReadBackupInfo(bytes.NewReader(good.Bytes())); err != nil || info.KeyID != "k1" {
		t.Error(info, err)
	}
	for _, n := range []int{0, backupChunk, 2 * backupChunk} {
		if err := k.SealBackup(&broken{n}, bytes.NewReader(plain), "v1", time.Now()); !errors.Is(err, errDown) {
			t.Error("đĩa đầy mà vẫn báo xong", n, err)
		}
		if _, err := k.OpenBackup(&broken{n}, bytes.NewReader(good.Bytes())); !errors.Is(err, errDown) {
			t.Error(n, err)
		}
		cut := io.MultiReader(bytes.NewReader(plain[:n+5]), iotest.ErrReader(errDown))
		if err := k.SealBackup(io.Discard, cut, "v1", time.Now()); !errors.Is(err, errDown) {
			t.Error("nguồn đứt giữa chừng mà vẫn báo xong", n, err)
		}
		cut = io.MultiReader(bytes.NewReader(good.Bytes()[:n+500]), iotest.ErrReader(errDown))
		if _, err := k.OpenBackup(io.Discard, cut); !errors.Is(err, errDown) {
			t.Error(n, err)
		}
	}
	if _, err := ring(t, "k9:"+key('a')).OpenBackup(io.Discard, bytes.NewReader(good.Bytes())); err == nil || !strings.Contains(err.Error(), `"k1"`) {
		t.Error(err)
	}
	for name, head := range map[string][]byte{
		"phần đầu quá dài":      binary.BigEndian.AppendUint16(nil, maxHeader+1),
		"phần đầu bị cắt":       append(binary.BigEndian.AppendUint16(nil, 9), '{'),
		"phần đầu không đọc ra": append(binary.BigEndian.AppendUint16(nil, 1), '{'),
	} {
		if _, err := ReadBackupInfo(bytes.NewReader(append([]byte(backupMagic), head...))); err == nil {
			t.Error(name)
		}
	}
}

func TestBadCiphertext(t *testing.T) {
	t.Parallel()
	k := ring(t, "k1:"+key('a'))
	for _, bad := range []string{"", "v1:k1", "v9:k1:AAAA", "v1:k9:AAAA", "v1:k1:???", "v1:k1:AAAA"} {
		if _, err := k.Decrypt(bad, "x"); err == nil {
			t.Error("phải từ chối", bad)
		}
	}
}
