// Package softkey là passkey bằng phần mềm, chỉ dùng trong kiểm thử.
package softkey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"fmt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
)

// Key ký được bằng khoá bất kỳ; Flags và Count sửa được để thử trường hợp hỏng.
type Key struct {
	ID     []byte
	Signer crypto.Signer
	Hash   crypto.Hash // 0: ký thẳng dữ liệu, như Ed25519
	Count  uint32
	Flags  byte // cờ của lượt dùng, mặc định có người chạm và đã kiểm tra
}

// New tạo passkey ES256.
func New() *Key {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return &Key{ID: []byte(rand.Text()), Signer: k, Hash: crypto.SHA256, Flags: 5}
}

func (k *Key) head(site string, flags byte) []byte {
	id := sha256.Sum256([]byte(site))
	return binary.BigEndian.AppendUint32(append(id[:], flags), k.Count)
}

func client(kind, origin string, challenge []byte) []byte {
	return fmt.Appendf(nil, `{"type":"webauthn.%s","challenge":"%s","origin":"%s","crossOrigin":false}`, kind, webauthn.Encode(challenge), origin)
}

// Create trả lời lượt thêm passkey ở trang s.
func (k *Key) Create(s webauthn.Site, challenge []byte) webauthn.Response {
	pub, _ := x509.MarshalPKIXPublicKey(k.Signer.Public())
	auth := append(k.head(s.ID, k.Flags|1<<6), make([]byte, 16)...)
	auth = append(binary.BigEndian.AppendUint16(auth, uint16(len(k.ID))), k.ID...)
	return webauthn.Response{ID: k.ID, ClientData: client("create", s.Origin, challenge), AuthData: auth, Public: pub}
}

// Get trả lời lượt đăng nhập ở trang s.
func (k *Key) Get(s webauthn.Site, challenge []byte) webauthn.Response {
	r := webauthn.Response{ID: k.ID, ClientData: client("get", s.Origin, challenge), AuthData: k.head(s.ID, k.Flags)}
	sum := sha256.Sum256(r.ClientData)
	data := append(append([]byte{}, r.AuthData...), sum[:]...)
	if k.Hash != 0 {
		sum = sha256.Sum256(data)
		data = sum[:]
	}
	r.Signature, _ = k.Signer.Sign(rand.Reader, data, k.Hash)
	return r
}
