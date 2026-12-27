package secret

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// Bản sao lưu được niêm phong theo từng khối AES-256-GCM. Nonce là số thứ tự khối kèm cờ "khối cuối",
// nên cắt cụt, đảo thứ tự hay ghép hai bản với nhau đều bị phát hiện. Mỗi bản có khoá riêng, suy ra
// từ khoá chính và một muối ngẫu nhiên. Khuôn dạng: magic, độ dài phần đầu, phần đầu JSON, các khối.
const (
	backupMagic = "PGWBACKUP1\n"
	backupChunk = 1 << 20
	backupInfo  = "paymentgateway backup v1"
	maxHeader   = 4 << 10
)

// BackupInfo là phần đầu không mã hoá của bản sao lưu; sửa nó thì mở không được.
type BackupInfo struct {
	KeyID     string    `json:"key_id"`
	Salt      []byte    `json:"salt"`
	Version   string    `json:"version"` // bản phần mềm đã tạo
	CreatedAt time.Time `json:"created_at"`
}

func (k *Keyring) backupAEAD(b BackupInfo) (cipher.AEAD, error) {
	raw, ok := k.raw[b.KeyID]
	if !ok {
		return nil, fmt.Errorf("bản sao lưu này dùng khoá chính %q, không có trong MASTER_KEYS", b.KeyID)
	}
	key, err := hkdf.Key(sha256.New, raw, b.Salt, backupInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func backupNonce(n uint64, last bool) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[3:11], n)
	if last {
		b[11] = 1
	}
	return b
}

// SealBackup mã hoá src bằng khoá chính đang hoạt động.
func (k *Keyring) SealBackup(dst io.Writer, src io.Reader, version string, now time.Time) error {
	info := BackupInfo{KeyID: k.active, Salt: make([]byte, 32), Version: version, CreatedAt: now.UTC().Truncate(time.Second)}
	rand.Read(info.Salt)
	aead, err := k.backupAEAD(info)
	if err != nil {
		return err
	}
	head, err := json.Marshal(info)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(dst, backupChunk+aead.Overhead())
	w.WriteString(backupMagic)
	w.Write(binary.BigEndian.AppendUint16(nil, uint16(len(head))))
	w.Write(head)
	r := bufio.NewReader(src)
	buf := make([]byte, backupChunk, backupChunk+aead.Overhead())
	for n := uint64(0); ; n++ {
		got, last, err := chunk(r, buf)
		if err != nil {
			return err
		}
		if _, err := w.Write(aead.Seal(buf[:0], backupNonce(n, last), buf[:got], head)); err != nil {
			return err
		}
		if last {
			return w.Flush()
		}
	}
}

// OpenBackup giải mã bản sao lưu ra dst. Dữ liệu được ghi dần, nên khi có lỗi thì phải bỏ hết những gì đã ghi.
func (k *Keyring) OpenBackup(dst io.Writer, src io.Reader) (BackupInfo, error) {
	r := bufio.NewReader(src)
	info, head, err := readHeader(r)
	if err != nil {
		return info, err
	}
	aead, err := k.backupAEAD(info)
	if err != nil {
		return info, err
	}
	buf := make([]byte, backupChunk+aead.Overhead())
	for n := uint64(0); ; n++ {
		got, last, err := chunk(r, buf)
		if err != nil {
			return info, err
		}
		plain, err := aead.Open(buf[:0], backupNonce(n, last), buf[:got], head)
		if err != nil {
			return info, errors.New("bản sao lưu bị hỏng, bị cắt cụt hoặc không khớp khoá chính")
		}
		if _, err := dst.Write(plain); err != nil {
			return info, err
		}
		if last {
			return info, nil
		}
	}
}

// ReadBackupInfo chỉ đọc phần đầu, chưa kiểm chứng.
func ReadBackupInfo(src io.Reader) (BackupInfo, error) {
	info, _, err := readHeader(bufio.NewReader(src))
	return info, err
}

func readHeader(r io.Reader) (info BackupInfo, head []byte, err error) {
	bad := errors.New("đây không phải bản sao lưu của PaymentGateway")
	pre := make([]byte, len(backupMagic)+2)
	if _, err := io.ReadFull(r, pre); err != nil || string(pre[:len(backupMagic)]) != backupMagic {
		return info, nil, bad
	}
	n := binary.BigEndian.Uint16(pre[len(backupMagic):])
	if n > maxHeader {
		return info, nil, bad
	}
	head = make([]byte, n)
	if _, err := io.ReadFull(r, head); err != nil || json.Unmarshal(head, &info) != nil {
		return info, nil, bad
	}
	return info, head, nil
}

// chunk đọc đầy buf hoặc tới hết, và cho biết còn dữ liệu phía sau hay không.
func chunk(r *bufio.Reader, buf []byte) (n int, last bool, err error) {
	n, err = io.ReadFull(r, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return n, true, nil
	}
	if err != nil {
		return n, false, err
	}
	if _, err = r.Peek(1); err == io.EOF {
		return n, true, nil
	}
	return n, false, err
}
