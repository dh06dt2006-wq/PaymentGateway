package secret

import (
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Mỗi merchant có một cặp khoá riêng. Bí mật được niêm phong bằng khoá công khai nên tiến trình chỉ
// nhập cấu hình (trang quản trị) không cần, và không thể, mở ra đọc. Khoá bí mật của cặp đó nằm trong
// database ở dạng được bọc; chỉ tiến trình gọi cổng mở được lớp bọc, và mỗi lần mở đều ghi lại.
const (
	boxVersion = "v2"
	sealInfo   = "paymentgateway merchant secret v2"
	wrapInfo   = "paymentgateway merchant key wrap v1"
	keyTTL     = 10 * time.Minute
)

// ErrSealed: tiến trình này không được giao quyền mở khoá của merchant.
var ErrSealed = errors.New("tiến trình này không có quyền mở khoá của merchant")

// Wrapper bọc khoá bí mật của từng merchant: bằng MASTER_KEYS, hoặc bằng một KMS bên ngoài.
type Wrapper interface {
	Wrap(ctx context.Context, plain []byte, aad string) (string, error)
	Unwrap(ctx context.Context, wrapped, aad string) ([]byte, error)
	Current(wrapped string) bool // lớp bọc dùng khoá đang hoạt động hay chưa
}

// DB là phần của pool và transaction mà Box cần.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type openKey struct {
	merchantID int64
	key        hpke.PrivateKey
	until      time.Time
}

type Box struct {
	wrapper Wrapper
	legacy  *Keyring // đọc bí mật của bản trước, mã hoá thẳng bằng MASTER_KEYS; nil thì không đọc được
	process string   // ghi vào nhật ký mở khoá
	sealed  bool

	mu    sync.Mutex
	cache map[int64]openKey
}

// NewBox: sealed là chỉ niêm phong, không mở.
func NewBox(w Wrapper, legacy *Keyring, process string, sealed bool) *Box {
	return &Box{wrapper: w, legacy: legacy, process: process, sealed: sealed, cache: map[int64]openKey{}}
}

// LocalBox dùng MASTER_KEYS cho mọi việc, đủ cho bản chạy một tiến trình.
func LocalBox(k *Keyring) *Box { return NewBox(k.Wrapper(), k, "local", false) }

func (b *Box) CanOpen() bool { return !b.sealed }

func kem() hpke.KEM   { return hpke.DHKEM(ecdh.X25519()) }
func kdf() hpke.KDF   { return hpke.HKDFSHA256() }
func aead() hpke.AEAD { return hpke.AES256GCM() }

func keyAAD(merchantID int64) string { return fmt.Sprintf("merchant:%d:key", merchantID) }

// hpke chỉ nhận ngữ cảnh qua info; mỗi lần niêm phong là một khoá phiên mới nên info có tác dụng như AAD.
func sealCtx(merchantID int64, aad string) []byte {
	return fmt.Appendf(nil, "%s|merchant:%d:%s", sealInfo, merchantID, aad)
}

func wrapCtx(aad string) []byte { return []byte(wrapInfo + "|" + aad) }

// Seal niêm phong plain cho merchant, gắn với aad: đem sang merchant khác hay trường khác thì mở không được.
func (b *Box) Seal(ctx context.Context, db DB, merchantID int64, plain, aad string) (string, error) {
	id, pub, err := b.active(ctx, db, merchantID)
	if err != nil {
		return "", err
	}
	ct, err := hpke.Seal(pub, kdf(), aead(), sealCtx(merchantID, aad), []byte(plain))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%s", boxVersion, id, base64.StdEncoding.EncodeToString(ct)), nil
}

// active trả khoá đang dùng của merchant, tạo mới nếu chưa có.
func (b *Box) active(ctx context.Context, db DB, merchantID int64) (id int64, pub hpke.PublicKey, err error) {
	for range 2 {
		var raw []byte
		err = db.QueryRow(ctx, `SELECT id, public_key FROM merchant_keys WHERE merchant_id=$1 AND active`, merchantID).Scan(&id, &raw)
		if err == nil {
			pub, err = kem().NewPublicKey(raw)
			return id, pub, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, nil, err
		}
		if err = b.create(ctx, db, merchantID); err != nil {
			return 0, nil, err
		}
	}
	return 0, nil, fmt.Errorf("không tạo được khoá cho merchant %d", merchantID)
}

func (b *Box) create(ctx context.Context, db DB, merchantID int64) error {
	key, err := kem().GenerateKey()
	if err != nil {
		return err
	}
	raw, err := key.Bytes()
	if err != nil {
		return err
	}
	wrapped, err := b.wrapper.Wrap(ctx, raw, keyAAD(merchantID))
	if err != nil {
		return fmt.Errorf("bọc khoá của merchant %d: %w", merchantID, err)
	}
	// Yêu cầu khác vừa tạo xong thì dùng khoá của yêu cầu đó.
	_, err = db.Exec(ctx, `INSERT INTO merchant_keys (merchant_id, public_key, wrapped) VALUES ($1,$2,$3)
		ON CONFLICT (merchant_id) WHERE active DO NOTHING`, merchantID, key.PublicKey().Bytes(), wrapped)
	return err
}

// parse tách số hiệu khoá; ok=false là bí mật dạng cũ.
func parse(s string) (id int64, ct []byte, ok bool, err error) {
	parts := strings.Split(s, ":")
	if parts[0] == version {
		return 0, nil, false, nil
	}
	bad := errors.New("bản mã sai định dạng")
	if len(parts) != 3 || parts[0] != boxVersion {
		return 0, nil, false, bad
	}
	if id, err = strconv.ParseInt(parts[1], 10, 64); err != nil {
		return 0, nil, false, bad
	}
	if ct, err = base64.StdEncoding.DecodeString(parts[2]); err != nil {
		return 0, nil, false, bad
	}
	return id, ct, true, nil
}

func (b *Box) Open(ctx context.Context, db DB, merchantID int64, s, aad string) (string, error) {
	if b.sealed {
		return "", ErrSealed
	}
	id, ct, ok, err := parse(s)
	if err != nil {
		return "", err
	}
	if !ok {
		if b.legacy == nil {
			return "", errors.New("bí mật còn ở dạng cũ: chạy rotate-keys một lần với MASTER_KEYS cũ")
		}
		return b.legacy.Decrypt(s, aad)
	}
	key, err := b.private(ctx, db, merchantID, id)
	if err != nil {
		return "", err
	}
	plain, err := hpke.Open(key, kdf(), aead(), sealCtx(merchantID, aad), ct)
	if err != nil {
		return "", errors.New("không mở được: sai khoá hoặc sai ngữ cảnh")
	}
	return string(plain), nil
}

// private mở lớp bọc khoá của merchant và nhớ trong ít phút. Không ghi được nhật ký thì không mở.
func (b *Box) private(ctx context.Context, db DB, merchantID, id int64) (hpke.PrivateKey, error) {
	b.mu.Lock()
	c, ok := b.cache[id]
	b.mu.Unlock()
	if ok && c.merchantID == merchantID && time.Now().Before(c.until) {
		return c.key, nil
	}
	var wrapped string
	err := db.QueryRow(ctx, `SELECT wrapped FROM merchant_keys WHERE id=$1 AND merchant_id=$2`, id, merchantID).Scan(&wrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("merchant %d không có khoá số %d", merchantID, id)
	}
	if err != nil {
		return nil, err
	}
	raw, err := b.wrapper.Unwrap(ctx, wrapped, keyAAD(merchantID))
	if err != nil {
		return nil, fmt.Errorf("mở khoá của merchant %d: %w", merchantID, err)
	}
	key, err := kem().NewPrivateKey(raw)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, `INSERT INTO key_opens (merchant_id, key_id, process) VALUES ($1,$2,$3)`, merchantID, id, b.process); err != nil {
		return nil, fmt.Errorf("ghi nhật ký mở khoá: %w", err)
	}
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, v := range b.cache {
		if now.After(v.until) {
			delete(b.cache, k)
		}
	}
	b.cache[id] = openKey{merchantID, key, now.Add(keyTTL)}
	return key, nil
}

// Reseal kiểm tra bí mật mở được và niêm phong lại nếu nó chưa dùng khoá đang hoạt động của merchant.
// dryRun chỉ cho biết có cần hay không.
func (b *Box) Reseal(ctx context.Context, db DB, merchantID int64, s, aad string, dryRun bool) (out string, changed bool, err error) {
	plain, err := b.Open(ctx, db, merchantID, s, aad)
	if err != nil {
		return s, false, err
	}
	if id, _, ok, _ := parse(s); ok {
		var active bool
		if err := db.QueryRow(ctx, `SELECT active FROM merchant_keys WHERE id=$1`, id).Scan(&active); err != nil || active {
			return s, false, err
		}
	}
	if dryRun {
		return s, true, nil
	}
	out, err = b.Seal(ctx, db, merchantID, plain, aad)
	return out, err == nil, err
}

// Rewrap bọc lại khoá của mọi merchant bằng khoá bọc đang hoạt động. dryRun chỉ đếm và thử mở.
func (b *Box) Rewrap(ctx context.Context, db DB, dryRun bool) (n int, err error) {
	type row struct {
		ID, MerchantID int64
		Wrapped        string
	}
	rows, _ := db.Query(ctx, `SELECT id, merchant_id, wrapped FROM merchant_keys ORDER BY id FOR UPDATE`)
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return 0, err
	}
	for _, r := range all {
		if b.wrapper.Current(r.Wrapped) {
			continue
		}
		raw, err := b.wrapper.Unwrap(ctx, r.Wrapped, keyAAD(r.MerchantID))
		if err != nil {
			return n, fmt.Errorf("mở khoá của merchant %d: %w", r.MerchantID, err)
		}
		if n++; dryRun {
			continue
		}
		w, err := b.wrapper.Wrap(ctx, raw, keyAAD(r.MerchantID))
		if err != nil {
			return n, err
		}
		if _, err := db.Exec(ctx, `UPDATE merchant_keys SET wrapped=$2 WHERE id=$1`, r.ID, w); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Replace ngừng dùng khoá hiện tại của merchant; Reseal sau đó sẽ chuyển từng bí mật sang khoá mới.
func (b *Box) Replace(ctx context.Context, db DB, merchantID int64) error {
	if _, err := db.Exec(ctx, `UPDATE merchant_keys SET active=false WHERE merchant_id=$1 AND active`, merchantID); err != nil {
		return err
	}
	return b.create(ctx, db, merchantID)
}

// DropRetired xoá hẳn khoá đã ngừng dùng của merchant. Chỉ gọi khi mọi bí mật đã được niêm phong lại.
func (b *Box) DropRetired(ctx context.Context, db DB, merchantID int64) error {
	_, err := db.Exec(ctx, `DELETE FROM merchant_keys WHERE merchant_id=$1 AND NOT active`, merchantID)
	return err
}

// localWrapper bọc bằng cặp khoá suy ra từ MASTER_KEYS. Tiến trình chỉ có phần công khai vẫn bọc được khoá
// cho merchant mới nhưng không mở được khoá nào.
type localWrapper struct {
	id   string
	pub  hpke.PublicKey
	priv map[string]hpke.PrivateKey
}

const wrapVersion = "m1"

func deriveWrapKey(master []byte) (hpke.PrivateKey, error) {
	ikm, err := hkdf.Key(sha256.New, master, nil, wrapInfo, 32)
	if err != nil {
		return nil, err
	}
	return kem().DeriveKeyPair(ikm)
}

func (k *Keyring) Wrapper() Wrapper {
	w := &localWrapper{id: k.active, priv: map[string]hpke.PrivateKey{}}
	for id, raw := range k.raw {
		key, err := deriveWrapKey(raw)
		if err != nil { // khoá đã được kiểm tra đủ 32 byte
			panic(err)
		}
		w.priv[id] = key
	}
	w.pub = w.priv[k.active].PublicKey()
	return w
}

// PublicKey là giá trị MASTER_PUBLIC_KEY cho tiến trình không được giữ MASTER_KEYS.
func (k *Keyring) PublicKey() string {
	w := k.Wrapper().(*localWrapper)
	return w.id + ":" + base64.StdEncoding.EncodeToString(w.pub.Bytes())
}

// ParsePublicKey đọc MASTER_PUBLIC_KEY.
func ParsePublicKey(s string) (Wrapper, error) {
	id, b64, ok := strings.Cut(strings.TrimSpace(s), ":")
	raw, err := base64.StdEncoding.DecodeString(b64)
	if !ok || id == "" || err != nil {
		return nil, errors.New("cần dạng <id>:<base64>, lấy bằng lệnh public-key")
	}
	pub, err := kem().NewPublicKey(raw)
	if err != nil {
		return nil, errors.New("không phải khoá công khai hợp lệ, lấy lại bằng lệnh public-key")
	}
	return &localWrapper{id: id, pub: pub}, nil
}

func (w *localWrapper) Current(s string) bool {
	return strings.HasPrefix(s, wrapVersion+":"+w.id+":")
}

func (w *localWrapper) Wrap(_ context.Context, plain []byte, aad string) (string, error) {
	ct, err := hpke.Seal(w.pub, kdf(), aead(), wrapCtx(aad), plain)
	return wrapVersion + ":" + w.id + ":" + base64.StdEncoding.EncodeToString(ct), err
}

func (w *localWrapper) Unwrap(_ context.Context, s, aad string) ([]byte, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 || parts[0] != wrapVersion {
		return nil, errors.New("khoá được bọc bằng cách khác, xem lại KMS_URL và MASTER_KEYS")
	}
	key, ok := w.priv[parts[1]]
	if !ok {
		return nil, fmt.Errorf("không có khoá chính %q", parts[1])
	}
	ct, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("bản mã sai định dạng")
	}
	plain, err := hpke.Open(key, kdf(), aead(), wrapCtx(aad), ct)
	if err != nil {
		return nil, errors.New("không mở được: sai khoá chính hoặc sai ngữ cảnh")
	}
	return plain, nil
}

// NewKeyring sinh một khoá chính mới, dùng cho công cụ và kiểm thử.
func NewKeyring(id string) *Keyring {
	raw := make([]byte, 32)
	rand.Read(raw)
	k, err := ParseKeyring(id + ":" + base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		panic(err)
	}
	return k
}

// Opening là các lần một tiến trình mở khoá của merchant trong một ngày.
type Opening struct {
	Day, Process string
	Times        int
	First, Last  time.Time
}

// Openings trả nhật ký mở khoá, mới nhất trước. Chỉ giữ 90 ngày.
func Openings(ctx context.Context, db DB, merchantID int64) ([]Opening, error) {
	rows, err := db.Query(ctx, `SELECT to_char(created_at AT TIME ZONE 'Asia/Ho_Chi_Minh', 'DD/MM/YYYY'), process, count(*), min(created_at), max(created_at)
		FROM key_opens WHERE merchant_id=$1 GROUP BY 1, 2, (created_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date ORDER BY (created_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date DESC, 2 LIMIT 500`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Opening])
}
