// Package webauthn kiểm tra passkey theo WebAuthn mức 2, phần đủ cho một lần đăng nhập. Chữ ký của passkey gắn với tên
// miền đang mở trong trình duyệt nên trang giả không xin được chữ ký dùng cho trang thật.
//
// Không kiểm tra chứng thực của hãng làm thiết bị (attestation): người thêm passkey đã đăng nhập xong nên khoá nào họ
// chọn cũng là khoá của họ. Nhờ vậy khoá công khai lấy thẳng dạng SPKI từ trình duyệt, không phải đọc CBOR.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strings"
)

// Site là nơi passkey dùng được. ID rỗng: địa chỉ này không dùng passkey được.
type Site struct{ ID, Origin string }

// NewSite đọc địa chỉ trang. Trình duyệt chỉ cho dùng passkey ở https với tên miền, hoặc ở localhost.
func NewSite(address string) Site {
	u, err := url.Parse(address)
	if err != nil || net.ParseIP(u.Hostname()) != nil || u.Hostname() == "" || u.Scheme != "https" && u.Hostname() != "localhost" {
		return Site{}
	}
	host := strings.ToLower(u.Host)
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	return Site{ID: strings.ToLower(u.Hostname()), Origin: u.Scheme + "://" + host}
}

// Key là một passkey đã lưu.
type Key struct {
	ID     []byte
	Public []byte // SPKI
	Count  uint32
}

// Response là các phần trình duyệt trả về. Create dùng Public, Get dùng Signature.
type Response struct{ ID, ClientData, AuthData, Public, Signature []byte }

// Decode đọc base64url không đệm. Chuỗi hỏng trả nil, các bước kiểm tra sau sẽ từ chối.
func Decode(s string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

func Encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

const (
	flagPresent  = 1 << 0 // có người chạm
	flagVerified = 1 << 2 // thiết bị đã kiểm tra vân tay, khuôn mặt hoặc mã khoá
	flagKey      = 1 << 6 // có kèm khoá mới
	headSize     = 32 + 1 + 4
	maxID        = 1023
)

var (
	ErrOrigin = errors.New("passkey được dùng ở một địa chỉ khác")
	ErrSign   = errors.New("passkey không hợp lệ")
	ErrCount  = errors.New("passkey có thể đã bị sao chép")
)

// check kiểm tra phần chung của hai lượt và trả số đếm của thiết bị.
func (s Site) check(kind string, challenge []byte, r Response) (uint32, error) {
	var c struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
	}
	if s.ID == "" || len(challenge) == 0 || json.Unmarshal(r.ClientData, &c) != nil || c.Type != kind ||
		subtle.ConstantTimeCompare(Decode(c.Challenge), challenge) != 1 || len(r.AuthData) < headSize {
		return 0, ErrSign
	}
	id := sha256.Sum256([]byte(s.ID))
	if c.Origin != s.Origin || c.CrossOrigin || !bytes.Equal(r.AuthData[:32], id[:]) {
		return 0, ErrOrigin
	}
	if f := r.AuthData[32]; f&flagPresent == 0 || f&flagVerified == 0 {
		return 0, ErrSign
	}
	return binary.BigEndian.Uint32(r.AuthData[33:]), nil
}

// Create kiểm tra lượt thêm passkey.
func (s Site) Create(challenge []byte, r Response) (Key, error) {
	count, err := s.check("webauthn.create", challenge, r)
	if err != nil {
		return Key{}, err
	}
	rest := r.AuthData[headSize:] // aaguid 16 byte, độ dài mã 2 byte, mã, rồi khoá
	if r.AuthData[32]&flagKey == 0 || len(rest) < 18 {
		return Key{}, ErrSign
	}
	if n := int(binary.BigEndian.Uint16(rest[16:])); n == 0 || n > maxID || len(rest) < 18+n || !bytes.Equal(rest[18:18+n], r.ID) {
		return Key{}, ErrSign
	}
	if _, err := publicKey(r.Public); err != nil {
		return Key{}, err
	}
	return Key{ID: r.ID, Public: r.Public, Count: count}, nil
}

// Get kiểm tra lượt đăng nhập bằng khoá k và trả số đếm mới cần lưu.
func (s Site) Get(challenge []byte, k Key, r Response) (uint32, error) {
	count, err := s.check("webauthn.get", challenge, r)
	if err != nil {
		return 0, err
	}
	pub, err := publicKey(k.Public)
	if err != nil {
		return 0, err
	}
	data := sha256.Sum256(r.ClientData)
	signed := append(bytes.Clone(r.AuthData), data[:]...)
	sum := sha256.Sum256(signed)
	ok := false
	switch p := pub.(type) {
	case *ecdsa.PublicKey:
		ok = ecdsa.VerifyASN1(p, sum[:], r.Signature)
	case *rsa.PublicKey:
		ok = rsa.VerifyPKCS1v15(p, crypto.SHA256, sum[:], r.Signature) == nil
	case ed25519.PublicKey:
		ok = ed25519.Verify(p, signed, r.Signature)
	}
	if !ok {
		return 0, ErrSign
	}
	// Passkey đồng bộ luôn báo 0. Khoá có đếm mà số không tăng thì có bản sao ở đâu đó.
	if (count != 0 || k.Count != 0) && count <= k.Count {
		return 0, ErrCount
	}
	return count, nil
}

// publicKey chỉ nhận ba loại khoá trang web xin: ES256, EdDSA, RS256.
func publicKey(der []byte) (crypto.PublicKey, error) {
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, ErrSign
	}
	switch p := pub.(type) {
	case *ecdsa.PublicKey:
		if p.Curve == elliptic.P256() {
			return p, nil
		}
	case *rsa.PublicKey:
		if p.N.BitLen() >= 2048 {
			return p, nil
		}
	case ed25519.PublicKey:
		return p, nil
	}
	return nil, ErrSign
}
