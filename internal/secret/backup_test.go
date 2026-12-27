package secret

import (
	"bytes"
	"io"
	"slices"
	"testing"
	"testing/iotest"
	"time"
)

func TestBackupSeal(t *testing.T) {
	k := ring(t, "k1:"+key('a'))
	seal := func(plain []byte) []byte {
		t.Helper()
		var out bytes.Buffer
		if err := k.SealBackup(&out, iotest.HalfReader(bytes.NewReader(plain)), "v1", time.Now()); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	for _, n := range []int{0, 1, backupChunk - 1, backupChunk, backupChunk + 1, 3 * backupChunk} {
		plain := bytes.Repeat([]byte{7}, n)
		var got bytes.Buffer
		info, err := ring(t, "k2:"+key('b')+",k1:"+key('a')).OpenBackup(&got, bytes.NewReader(seal(plain)))
		if err != nil || !bytes.Equal(got.Bytes(), plain) || info.KeyID != "k1" || info.Version != "v1" {
			t.Error(n, info, err)
		}
	}
	plain := bytes.Repeat([]byte("dữ liệu"), backupChunk/3)
	good := seal(plain)
	head := bytes.IndexByte(good, '}') + 1
	full := backupChunk + 16
	flip := func(i int) []byte { b := slices.Clone(good); b[i] ^= 1; return b }
	swapped := slices.Concat(good[:head], good[head+full:head+2*full], good[head:head+full], good[head+2*full:])
	for name, b := range map[string][]byte{
		"rỗng": nil, "file lạ": []byte("PGDMP..."), "sửa phần đầu": flip(head - 5), "sửa nội dung": flip(head + 100),
		"cắt đúng ranh giới khối": good[:head+full], "mất byte cuối": good[:len(good)-1], "chỉ còn phần đầu": good[:head],
		"thừa dữ liệu": append(slices.Clone(good), 1), "đảo khối": swapped,
	} {
		if _, err := k.OpenBackup(io.Discard, bytes.NewReader(b)); err == nil {
			t.Error("phải từ chối:", name)
		}
	}
	if _, err := ring(t, "k1:"+key('z')).OpenBackup(io.Discard, bytes.NewReader(good)); err == nil {
		t.Error("sai khoá chính mà vẫn mở được")
	}
	if bytes.Contains(good, []byte("dữ liệu")) || bytes.Equal(good, seal(plain)) {
		t.Error("lộ nội dung hoặc dùng lại khoá")
	}
}

func TestKeyTailAndReseal(t *testing.T) {
	k := ring(t, "k2:"+key('b')+",k1:"+key('a'))
	tail := key('b')[len(key('b'))-9 : len(key('b'))-1] // bỏ dấu = ở cuối
	for in, want := range map[string]bool{tail: true, " " + tail + "= ": true, tail[1:] + "=": true, tail[2:]: false, "": false, "k2:" + key('b'): false, key('a')[35:43]: false} {
		if k.HasTail(in) != want {
			t.Errorf("%q: muốn %v", in, want)
		}
	}
	old := ring(t, "k1:"+key('a')).Encrypt("v", "x")
	enc, changed, err := k.Reseal(old, "x")
	if err != nil || !changed || !k.IsCurrent(enc) {
		t.Error(changed, err)
	}
	if again, changed, err := k.Reseal(enc, "x"); err != nil || changed || again != enc {
		t.Error("đã mới thì giữ nguyên", err)
	}
	if _, _, err := k.Reseal(enc, "y"); err == nil {
		t.Error("đang dùng khoá mới nhưng không giải mã được thì phải báo")
	}
}
