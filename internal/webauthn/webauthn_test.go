package webauthn_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn/softkey"
)

func TestNewSite(t *testing.T) {
	for in, want := range map[string]webauthn.Site{
		"https://Admin.Example.com":     {ID: "admin.example.com", Origin: "https://admin.example.com"},
		"https://admin.example.com:443": {ID: "admin.example.com", Origin: "https://admin.example.com"},
		"https://a.example:8443":        {ID: "a.example", Origin: "https://a.example:8443"},
		"http://localhost:8080":         {ID: "localhost", Origin: "http://localhost:8080"},
		"http://a.example":              {}, // trình duyệt chỉ cho https
		"https://192.0.2.1":             {},
		"https://[::1]":                 {},
		"https://":                      {},
		"http://%":                      {},
	} {
		if got := webauthn.NewSite(in); got != want {
			t.Errorf("%s: %+v", in, got)
		}
	}
}

var site = webauthn.NewSite("https://admin.example")

func TestKeys(t *testing.T) {
	c := []byte("cau do")
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	for name, k := range map[string]*softkey.Key{
		"ES256": softkey.New(),
		"RS256": {ID: []byte("r"), Signer: rsaKey, Hash: crypto.SHA256, Flags: 5},
		"EdDSA": {ID: []byte("e"), Signer: edKey, Flags: 5},
	} {
		k.Count = 7
		saved, err := site.Create(c, k.Create(site, c))
		if err != nil || !bytes.Equal(saved.ID, k.ID) || saved.Count != 7 {
			t.Fatal(name, saved, err)
		}
		k.Count = 8
		if n, err := site.Get(c, saved, k.Get(site, c)); n != 8 || err != nil {
			t.Error(name, n, err)
		}
		r := k.Get(site, c)
		r.Signature[len(r.Signature)-1] ^= 1
		if _, err := site.Get(c, saved, r); err != webauthn.ErrSign {
			t.Error(name, "chữ ký sai", err)
		}
		k.Count = 7
		if _, err := site.Get(c, saved, k.Get(site, c)); err != webauthn.ErrCount {
			t.Error(name, "số đếm không tăng là dấu hiệu bị sao chép", err)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	short, _ := rsa.GenerateKey(rand.Reader, 1024)
	for name, signer := range map[string]crypto.Signer{"P-384": p384, "RSA 1024": short} {
		k := softkey.Key{ID: []byte("x"), Signer: signer, Flags: 5}
		if _, err := site.Create(c, k.Create(site, c)); err != webauthn.ErrSign {
			t.Error(name, err)
		}
	}
}

// Passkey đồng bộ luôn báo số đếm 0.
func TestSyncedKey(t *testing.T) {
	c, k := []byte("c"), softkey.New()
	saved, err := site.Create(c, k.Create(site, c))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := site.Get(c, saved, k.Get(site, c)); err != nil {
			t.Error(err)
		}
	}
}

func TestRefused(t *testing.T) {
	c, k := []byte("cau do"), softkey.New()
	saved, err := site.Create(c, k.Create(site, c))
	if err != nil {
		t.Fatal(err)
	}
	fake := webauthn.Site{ID: "admin.example", Origin: "https://admin.example.evil"}
	other := webauthn.NewSite("https://evil.example")
	weak := *k
	weak.Flags = 1
	absent := *k
	absent.Flags = 4
	edit := func(r webauthn.Response, f func(*webauthn.Response)) webauthn.Response { f(&r); return r }
	swap := func(old, new string) func(*webauthn.Response) {
		return func(r *webauthn.Response) { r.ClientData = bytes.Replace(r.ClientData, []byte(old), []byte(new), 1) }
	}
	for name, x := range map[string]struct {
		r    webauthn.Response
		want error
	}{
		"origin giả":             {k.Get(fake, c), webauthn.ErrOrigin},
		"trang khác":             {k.Get(other, c), webauthn.ErrOrigin},
		"nhúng trong trang khác": {edit(k.Get(site, c), swap(`"crossOrigin":false`, `"crossOrigin":true`)), webauthn.ErrOrigin},
		"chưa kiểm tra người":    {weak.Get(site, c), webauthn.ErrSign},
		"không ai chạm":          {absent.Get(site, c), webauthn.ErrSign},
		"câu đố khác":            {k.Get(site, []byte("khac")), webauthn.ErrSign},
		"khoá khác":              {softkey.New().Get(site, c), webauthn.ErrSign},
		"loại khác":              {edit(k.Get(site, c), swap("webauthn.get", "webauthn.create")), webauthn.ErrSign},
		"không phải JSON":        {edit(k.Get(site, c), func(r *webauthn.Response) { r.ClientData = nil }), webauthn.ErrSign},
		"thiếu dữ liệu":          {edit(k.Get(site, c), func(r *webauthn.Response) { r.AuthData = r.AuthData[:36] }), webauthn.ErrSign},
		"sửa sau khi ký":         {edit(k.Get(site, c), func(r *webauthn.Response) { r.AuthData[36]++ }), webauthn.ErrSign},
	} {
		if _, err := site.Get(c, saved, x.r); err != x.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := site.Get(nil, saved, k.Get(site, nil)); err != webauthn.ErrSign {
		t.Error("phiên không có câu đố thì không nhận gì", err)
	}
	if _, err := (webauthn.Site{}).Get(c, saved, k.Get(webauthn.Site{}, c)); err != webauthn.ErrSign {
		t.Error("địa chỉ không dùng được passkey", err)
	}
	if _, err := site.Get(c, webauthn.Key{Public: []byte("hong")}, k.Get(site, c)); err != webauthn.ErrSign {
		t.Error("khoá đã lưu bị hỏng", err)
	}

	for name, r := range map[string]webauthn.Response{
		"lượt dùng chứ không phải thêm": k.Get(site, c),
		"không kèm khoá":                edit(k.Create(site, c), func(r *webauthn.Response) { r.AuthData[32] &^= 1 << 6 }),
		"cụt":                           edit(k.Create(site, c), func(r *webauthn.Response) { r.AuthData = r.AuthData[:60] }),
		"mã khác":                       edit(k.Create(site, c), func(r *webauthn.Response) { r.ID = []byte("khac") }),
		"khoá công khai hỏng":           edit(k.Create(site, c), func(r *webauthn.Response) { r.Public = r.Public[1:] }),
	} {
		if _, err := site.Create(c, r); err != webauthn.ErrSign {
			t.Errorf("%s: %v", name, err)
		}
	}
	if webauthn.Decode("a+b") != nil {
		t.Error("chỉ nhận base64url")
	}
}
