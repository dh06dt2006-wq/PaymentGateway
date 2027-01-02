package secret

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const kmsVersion = "kms1:"

// transit bọc khoá bằng HashiCorp Vault hoặc OpenBao (transit engine): khoá chính không bao giờ rời
// KMS, và quyền mã hoá, giải mã được giao riêng cho từng tiến trình.
type transit struct {
	encrypt, decrypt string
	token            func() (string, error)
	client           *http.Client
}

// NewTransit nhận địa chỉ khoá dạng https://vault.example/v1/transit/keys/<tên>. Khoá phải là
// aes256-gcm96 để gắn được ngữ cảnh.
func NewTransit(raw string, token func() (string, error)) (Wrapper, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("cần dạng https://vault.example/v1/transit/keys/<tên khoá>")
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, errors.New("phải dùng https, trừ khi KMS chạy trên cùng máy")
	}
	mount, name, ok := strings.Cut(u.Path, "/keys/")
	if !ok || mount == "" || name == "" || strings.Contains(name, "/") {
		return nil, errors.New("cần dạng https://vault.example/v1/transit/keys/<tên khoá>")
	}
	base := u.Scheme + "://" + u.Host + mount
	return &transit{encrypt: base + "/encrypt/" + name, decrypt: base + "/decrypt/" + name, token: token,
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// StaticToken dùng mãi một token.
func StaticToken(token string) func() (string, error) {
	return func() (string, error) { return token, nil }
}

// TokenFile đọc lại file mỗi lần gọi, vì agent của Vault thay token định kỳ.
func TokenFile(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		return strings.TrimSpace(string(b)), err
	}
}

func (t *transit) call(ctx context.Context, url string, in map[string]string) (map[string]string, error) {
	token, err := t.token()
	if err != nil {
		return nil, fmt.Errorf("KMS_TOKEN: %w", err)
	}
	// Địa chỉ đã được NewTransit đọc thử.
	req := must(http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(must(json.Marshal(in)))))
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")
	res, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("không gọi được KMS: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return nil, errors.New("KMS từ chối: token hết hạn hoặc không có quyền này")
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if res.StatusCode != http.StatusOK { // không chép nội dung trả về vào nhật ký
		return nil, fmt.Errorf("KMS trả HTTP %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return nil, errors.New("KMS trả nội dung không đọc được")
	}
	got := map[string]string{}
	for k, v := range out.Data {
		if s, ok := v.(string); ok {
			got[k] = s
		}
	}
	return got, nil
}

// Current: KMS tự giữ các phiên bản cũ của khoá nên không cần bọc lại khi xoay khoá ở đó.
func (t *transit) Current(s string) bool { return strings.HasPrefix(s, kmsVersion) }

func (t *transit) Wrap(ctx context.Context, plain []byte, aad string) (string, error) {
	out, err := t.call(ctx, t.encrypt, map[string]string{"plaintext": base64.StdEncoding.EncodeToString(plain), "associated_data": base64.StdEncoding.EncodeToString([]byte(aad))})
	if err != nil {
		return "", err
	}
	if out["ciphertext"] == "" {
		return "", errors.New("KMS không trả bản mã")
	}
	return kmsVersion + out["ciphertext"], nil
}

func (t *transit) Unwrap(ctx context.Context, s, aad string) ([]byte, error) {
	ct, ok := strings.CutPrefix(s, kmsVersion)
	if !ok {
		return nil, errors.New("khoá này được bọc bằng MASTER_KEYS: chạy rotate-keys với cả MASTER_KEYS và KMS_URL")
	}
	out, err := t.call(ctx, t.decrypt, map[string]string{"ciphertext": ct, "associated_data": base64.StdEncoding.EncodeToString([]byte(aad))})
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out["plaintext"])
}

type withOld struct {
	Wrapper
	old Wrapper
}

// WithOld thêm khả năng mở khoá đã bọc bằng old, để chuyển sang cách bọc mới.
func WithOld(w, old Wrapper) Wrapper { return withOld{w, old} }

func (w withOld) Unwrap(ctx context.Context, s, aad string) ([]byte, error) {
	if w.Wrapper.Current(s) {
		return w.Wrapper.Unwrap(ctx, s, aad)
	}
	return w.old.Unwrap(ctx, s, aad)
}
