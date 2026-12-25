package secret

import (
	"encoding/base64"
	"strings"
	"testing"
)

func key(b byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32)))
}

func ring(t *testing.T, s string) *Keyring {
	t.Helper()
	k, err := ParseKeyring(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestEncryptBoundToContext(t *testing.T) {
	k := ring(t, "k1:"+key('a'))
	ct := k.Encrypt("bí mật", "channel:x:secret")
	if got, err := k.Decrypt(ct, "channel:x:secret"); err != nil || got != "bí mật" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := k.Decrypt(ct, "channel:y:secret"); err == nil {
		t.Fatal("bản mã chép sang kênh khác vẫn giải mã được")
	}
	if ct == k.Encrypt("bí mật", "channel:x:secret") {
		t.Fatal("nonce bị dùng lại")
	}
}

func TestRotation(t *testing.T) {
	old := ring(t, "k1:"+key('a')).Encrypt("v", "x")
	k := ring(t, "k2:"+key('b')+",k1:"+key('a'))
	if got, err := k.Decrypt(old, "x"); err != nil || got != "v" || k.IsCurrent(old) {
		t.Fatalf("got %q, %v", got, err)
	}
	if !k.IsCurrent(k.Encrypt("v", "x")) {
		t.Fatal("phải mã hoá bằng khoá đầu tiên")
	}
	if _, err := ring(t, "k2:"+key('b')).Decrypt(old, "x"); err == nil {
		t.Fatal("thiếu khoá cũ mà vẫn giải mã được")
	}
}

func TestParseKeyringRejects(t *testing.T) {
	for _, s := range []string{"", "k1", "k1:abc", "k1:" + key('a') + ",k1:" + key('b')} {
		if _, err := ParseKeyring(s); err == nil {
			t.Errorf("chấp nhận %q", s)
		}
	}
}
