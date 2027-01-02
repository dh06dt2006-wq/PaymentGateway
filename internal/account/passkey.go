package account

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
)

const maxPasskeys = 10

// Passkey là một khoá đăng nhập nằm trong thiết bị hoặc trình quản lý mật khẩu của người dùng.
type Passkey struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// UsePasskeys bật passkey cho trang quản trị ở adminURL. Địa chỉ là IP hoặc http thì trình duyệt không cho dùng.
func (s *Service) UsePasskeys(adminURL string) { s.site = webauthn.NewSite(adminURL) }

// Site là tên miền passkey gắn vào, ID rỗng nếu không dùng được.
func (s *Service) Site() webauthn.Site { return s.site }

func (s *Service) Passkeys(ctx context.Context, userID int64) ([]Passkey, error) {
	rows, _ := s.db.Query(ctx, `SELECT id, name, created_at, last_used_at FROM passkeys WHERE user_id=$1 AND rp_id=$2 ORDER BY id`, userID, s.site.ID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Passkey])
}

// Ceremony là dữ liệu trang cần để gọi trình duyệt.
type Ceremony struct {
	Site      string
	Challenge string
	UserID    string
	Keys      string // mã các passkey đã có, cách nhau bằng dấu cách
}

// StartPasskey trả câu đố cho lượt thêm hoặc dùng passkey của phiên này. Mở nhiều tab thì các tab chung một câu đố.
func (s *Service) StartPasskey(ctx context.Context, token string, u User) (Ceremony, error) {
	raw := make([]byte, 32)
	rand.Read(raw)
	var ids [][]byte
	err := s.db.QueryRow(ctx, `UPDATE admin_sessions SET challenge=coalesce(challenge,$2) WHERE token_hash=$1
		RETURNING challenge, ARRAY(SELECT credential_id FROM passkeys WHERE user_id=$3 AND rp_id=$4 ORDER BY id)`, hashToken(token), raw, u.ID, s.site.ID).Scan(&raw, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errSession
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = webauthn.Encode(id)
	}
	return Ceremony{Site: s.site.ID, Challenge: webauthn.Encode(raw), UserID: webauthn.Encode(hashToken("passkey:" + u.Email)), Keys: strings.Join(keys, " ")}, err
}

// takeChallenge lấy câu đố ra khỏi phiên nên mỗi câu chỉ được thử một lần, kể cả khi sai.
func (s *Service) takeChallenge(ctx context.Context, token string) (c []byte, err error) {
	err = s.db.QueryRow(ctx, `UPDATE admin_sessions n SET challenge=NULL FROM admin_sessions o WHERE n.token_hash=$1 AND o.token_hash=n.token_hash RETURNING o.challenge`, hashToken(token)).Scan(&c)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errSession
	}
	return c, err
}

// passkeyError đổi lỗi kỹ thuật thành câu hiện được.
func (s *Service) passkeyError(err error) error {
	switch {
	case errors.Is(err, webauthn.ErrOrigin):
		return Error("Passkey chỉ dùng được khi mở trang quản trị ở " + s.site.Origin + ".")
	case errors.Is(err, webauthn.ErrCount):
		return Error("Passkey này có thể đã bị sao chép nên không được nhận. Hãy vào bằng mã dự phòng rồi gỡ nó.")
	}
	return Error("Không kiểm tra được passkey. Hãy tải lại trang rồi thử lại.")
}

// AddPasskey lưu passkey vừa tạo. Từ lúc này mã 6 số không còn dùng để đăng nhập tài khoản được nữa.
func (s *Service) AddPasskey(ctx context.Context, token string, u User, name string, r webauthn.Response) error {
	if name = strings.TrimSpace(name); name == "" || utf8.RuneCountInString(name) > 60 {
		return Error("Đặt tên cho passkey, tối đa 60 ký tự.")
	}
	c, err := s.takeChallenge(ctx, token)
	if err != nil {
		return err
	}
	k, err := s.site.Create(c, r)
	if err != nil {
		return s.passkeyError(err)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM passkeys WHERE user_id=u.id) FROM admin_users u WHERE u.id=$1 FOR UPDATE`, u.ID).Scan(&n); err != nil {
			return err
		}
		if n >= maxPasskeys {
			return Error("Mỗi tài khoản có tối đa 10 passkey. Hãy gỡ bớt passkey không dùng.")
		}
		tag, err := tx.Exec(ctx, `INSERT INTO passkeys (user_id, rp_id, credential_id, public_key, sign_count, name) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (credential_id) DO NOTHING`,
			u.ID, s.site.ID, k.ID, k.Public, k.Count, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return Error("Passkey này đã được thêm.")
		}
		return audit.Write(ctx, tx, u.Actor(), 0, "user.passkey_add", u.Email, name)
	})
}

// RemovePasskey gỡ một passkey của chính người dùng. Hết passkey thì đăng nhập lại bằng mã 6 số.
func (s *Service) RemovePasskey(ctx context.Context, u User, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `DELETE FROM passkeys WHERE id=$1 AND user_id=$2 RETURNING name`, id, u.ID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Passkey này đã được gỡ.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, u.Actor(), 0, "user.passkey_remove", u.Email, name)
	})
}

// ConfirmPasskey hoàn tất đăng nhập, hoặc xác nhận lại trước thao tác nhạy cảm, bằng passkey.
func (s *Service) ConfirmPasskey(ctx context.Context, token string, u User, r webauthn.Response, ip string) (string, error) {
	c, err := s.takeChallenge(ctx, token)
	if err != nil {
		return "", err
	}
	return s.confirm(ctx, token, u, ip, func(tx pgx.Tx) (bool, error) {
		k := webauthn.Key{ID: r.ID}
		err := tx.QueryRow(ctx, `SELECT public_key, sign_count FROM passkeys WHERE credential_id=$1 AND user_id=$2 AND rp_id=$3 FOR UPDATE`, r.ID, u.ID, s.site.ID).Scan(&k.Public, &k.Count)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, Error("Passkey này không thuộc tài khoản đang đăng nhập.")
		}
		if err != nil {
			return false, err
		}
		n, err := s.site.Get(c, k, r)
		if err != nil {
			return false, s.passkeyError(err)
		}
		_, err = tx.Exec(ctx, `UPDATE passkeys SET sign_count=$2, last_used_at=now() WHERE credential_id=$1`, r.ID, n)
		return false, err
	})
}
