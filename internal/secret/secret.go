// Package secret mã hoá key tích hợp bằng AES-256-GCM với nhiều khoá chính.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const version = "v1"

// Keyring giữ các khoá chính. Khoá đầu dùng để mã hoá, tất cả dùng để giải mã.
type Keyring struct {
	active string
	aeads  map[string]cipher.AEAD
	raw    map[string][]byte // để suy ra khoá của bản sao lưu
}

// ParseKeyring đọc chuỗi dạng "k2:<base64>,k1:<base64>", mỗi khoá 32 byte.
func ParseKeyring(s string) (*Keyring, error) {
	k := &Keyring{aeads: map[string]cipher.AEAD{}, raw: map[string][]byte{}}
	for part := range strings.SplitSeq(s, ",") {
		id, b64, ok := strings.Cut(strings.TrimSpace(part), ":")
		if !ok || id == "" {
			return nil, errors.New("cần dạng <id>:<base64>[,<id>:<base64>]")
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("khoá %q phải là base64 của đúng 32 byte", id)
		}
		if _, dup := k.aeads[id]; dup {
			return nil, fmt.Errorf("trùng id khoá %q", id)
		}
		k.aeads[id] = gcm(raw)
		k.raw[id] = raw
		if k.active == "" {
			k.active = id
		}
	}
	return k, nil
}

// must dùng cho phép mật mã chỉ hỏng khi chương trình sai, như khoá sai độ dài đã được kiểm tra từ trước. Dừng hẳn còn hơn
// ghi ra dữ liệu không mở lại được.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// gcm nhận khoá 32 byte.
func gcm(key []byte) cipher.AEAD { return must(cipher.NewGCM(must(aes.NewCipher(key)))) }

// Encrypt mã hoá plain, gắn với aad: bản mã không giải mã được ở ngữ cảnh khác.
func (k *Keyring) Encrypt(plain, aad string) string {
	aead := k.aeads[k.active]
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce) // crypto/rand không trả lỗi từ Go 1.24
	ct := aead.Seal(nonce, nonce, []byte(plain), []byte(aad))
	return version + ":" + k.active + ":" + base64.StdEncoding.EncodeToString(ct)
}

func (k *Keyring) Decrypt(s, aad string) (string, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 || parts[0] != version {
		return "", errors.New("bản mã sai định dạng")
	}
	aead, ok := k.aeads[parts[1]]
	if !ok {
		return "", fmt.Errorf("không có khoá chính %q", parts[1])
	}
	raw, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(raw) < aead.NonceSize() {
		return "", errors.New("bản mã sai định dạng")
	}
	n := aead.NonceSize()
	plain, err := aead.Open(nil, raw[:n], raw[n:], []byte(aad))
	if err != nil {
		return "", errors.New("không giải mã được: sai khoá hoặc sai ngữ cảnh")
	}
	return string(plain), nil
}

// Reseal kiểm tra bản mã giải được, và mã hoá lại nếu nó còn dùng khoá cũ.
func (k *Keyring) Reseal(s, aad string) (out string, changed bool, err error) {
	plain, err := k.Decrypt(s, aad)
	if err != nil || k.IsCurrent(s) {
		return s, false, err
	}
	return k.Encrypt(plain, aad), true, nil
}

// HasTail cho biết tail có đúng là 8 ký tự cuối của khoá đang hoạt động không. Dùng để hỏi
// người cài đã cất bản sao khoá chưa mà không bắt họ dán cả khoá vào trình duyệt. Có người tính cả
// dấu = ở cuối vào 8 ký tự, nên 7 ký tự thật cũng nhận.
func (k *Keyring) HasTail(tail string) bool {
	full := strings.TrimRight(base64.StdEncoding.EncodeToString(k.raw[k.active]), "=")
	tail = strings.TrimRight(strings.TrimSpace(tail), "=")
	n := len(tail)
	return (n == 7 || n == 8) && subtle.ConstantTimeCompare([]byte(tail), []byte(full[len(full)-n:])) == 1
}

// IsCurrent cho biết bản mã đã dùng khoá đang hoạt động hay chưa.
func (k *Keyring) IsCurrent(s string) bool {
	return strings.HasPrefix(s, version+":"+k.active+":")
}
