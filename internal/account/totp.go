package account

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

const (
	totpStep      = 30
	recoveryCount = 8
	pendingTTL    = 10 * time.Minute // từ lúc đúng mật khẩu tới lúc nhập mã
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpAAD(userID int64) string { return fmt.Sprintf("admin_user:%d:totp", userID) }

// TOTP tính mã 6 số theo RFC 6238 (SHA-1, 30 giây), dạng mọi ứng dụng xác thực đều đọc được.
func TOTP(secret string, step int64) string {
	key, err := b32.DecodeString(secret)
	if err != nil {
		return ""
	}
	m := hmac.New(sha1.New, key)
	binary.Write(m, binary.BigEndian, step)
	h := m.Sum(nil)
	o := h[len(h)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(h[o:])&0x7fffffff)%1_000_000)
}

func Step(t time.Time) int64 { return t.Unix() / totpStep }

// SetupURI là nội dung mã QR cho ứng dụng xác thực.
func SetupURI(email, secret string) string {
	return "otpauth://totp/PaymentGateway:" + url.PathEscape(email) + "?issuer=PaymentGateway&secret=" + secret
}

// StartTOTP trả khoá để người dùng nạp vào ứng dụng xác thực. Tải lại trang vẫn là khoá cũ.
func (s *Service) StartTOTP(ctx context.Context, u User) (string, error) {
	var sec string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var enc string
		var on bool
		if err := tx.QueryRow(ctx, `SELECT totp_secret, totp_enabled FROM admin_users WHERE id=$1 FOR UPDATE`, u.ID).Scan(&enc, &on); err != nil {
			return err
		}
		if on {
			return Error("Tài khoản đã bật xác thực hai bước.")
		}
		if enc != "" {
			var err error
			sec, err = s.keys.Decrypt(enc, totpAAD(u.ID))
			return err
		}
		raw := make([]byte, 20)
		rand.Read(raw)
		sec = b32.EncodeToString(raw)
		_, err := tx.Exec(ctx, `UPDATE admin_users SET totp_secret=$2 WHERE id=$1`, u.ID, s.keys.Encrypt(sec, totpAAD(u.ID)))
		return err
	})
	return sec, err
}

func normalize(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
}

// useCode kiểm tra và dùng luôn một mã: mã 6 số chỉ đúng một lần, mã dự phòng bị xoá. Có passkey thì mã 6 số không
// được nhận, nếu không trang giả chỉ việc xin mã 6 số thay cho passkey.
func (s *Service) useCode(ctx context.Context, tx pgx.Tx, u User, code string) (recovery bool, err error) {
	if code = normalize(code); len(code) != 6 {
		tag, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1 AND code_hash=$2`, u.ID, hashToken(code))
		if err == nil && tag.RowsAffected() == 0 {
			err = errBadCode
		}
		return true, err
	}
	var enc string
	var last int64
	var passkey bool
	if err := tx.QueryRow(ctx, `SELECT totp_secret, totp_last_step, EXISTS (SELECT 1 FROM passkeys WHERE user_id=u.id AND rp_id=$2) FROM admin_users u WHERE id=$1 FOR UPDATE`, u.ID, s.site.ID).Scan(&enc, &last, &passkey); err != nil {
		return false, err
	}
	if passkey {
		return false, Error("Tài khoản này đăng nhập bằng passkey nên không nhận mã 6 số. Không có passkey thì nhập một mã dự phòng.")
	}
	if enc == "" {
		return false, errBadCode
	}
	sec, err := s.keys.Decrypt(enc, totpAAD(u.ID))
	if err != nil {
		return false, err
	}
	now := Step(time.Now())
	for step := now - 1; step <= now+1; step++ { // đồng hồ điện thoại có thể lệch một chút
		if step > last && subtle.ConstantTimeCompare([]byte(TOTP(sec, step)), []byte(code)) == 1 {
			_, err := tx.Exec(ctx, `UPDATE admin_users SET totp_last_step=$2 WHERE id=$1`, u.ID, step)
			return false, err
		}
	}
	return false, errBadCode
}

const errBadCode = Error("Mã không đúng hoặc đã dùng. Hãy chờ ứng dụng hiện mã mới rồi nhập lại.")

// limited chạy một lần kiểm tra mã, có chặn dò.
func (s *Service) limited(ctx context.Context, u User, check func() error) error {
	key := fmt.Sprint("otp:", u.ID)
	if err := s.attempt(ctx, key); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	// Việc đã xong hẳn rồi: báo lỗi ở đây thì người dùng mất phiên mới và mã dự phòng vừa cấp. Lần đếm dư tự hết sau 15 phút.
	s.clear(ctx, key)
	return nil
}

const errSession = Error("Phiên đăng nhập đã hết hạn.")

// elevate đổi token để phiên đã qua hai bước không dùng lại token cấp lúc mới có mật khẩu.
func elevate(ctx context.Context, tx pgx.Tx, token string) (string, error) {
	next := rand.Text() + rand.Text()
	tag, err := tx.Exec(ctx, `UPDATE admin_sessions SET token_hash=$2, confirmed_at=now(), expires_at=$3, challenge=NULL WHERE token_hash=$1`,
		hashToken(token), hashToken(next), time.Now().Add(SessionTTL))
	if err == nil && tag.RowsAffected() == 0 {
		err = errSession
	}
	return next, err
}

// EnableTOTP bật xác thực hai bước sau khi người dùng nhập đúng mã đầu tiên. Mã dự phòng chỉ trả một lần.
func (s *Service) EnableTOTP(ctx context.Context, token string, u User, code, ip string) (next string, recovery []string, err error) {
	if len(normalize(code)) != 6 {
		return "", nil, errBadCode
	}
	err = s.limited(ctx, u, func() error {
		return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := s.useCode(ctx, tx, u, code); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE admin_users SET totp_enabled=true WHERE id=$1 AND NOT totp_enabled`, u.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return Error("Tài khoản đã bật xác thực hai bước.")
			}
			if _, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, u.ID); err != nil {
				return err
			}
			for range recoveryCount {
				c := rand.Text()[:16]
				if _, err := tx.Exec(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1,$2)`, u.ID, hashToken(c)); err != nil {
					return err
				}
				recovery = append(recovery, c[:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:])
			}
			if next, err = elevate(ctx, tx, token); err != nil {
				return err
			}
			return audit.Write(ctx, tx, u.Actor(), 0, "user.totp_enable", u.Email, ip)
		})
	})
	if err != nil {
		return "", nil, err
	}
	return next, recovery, nil
}

// Confirm nhập mã để hoàn tất đăng nhập, hoặc xác nhận lại trước thao tác nhạy cảm.
func (s *Service) Confirm(ctx context.Context, token string, u User, code, ip string) (next string, err error) {
	if !u.HasTOTP {
		return "", Error("Tài khoản chưa bật xác thực hai bước.")
	}
	err = s.limited(ctx, u, func() error {
		next, err = s.confirm(ctx, token, u, ip, func(tx pgx.Tx) (bool, error) { return s.useCode(ctx, tx, u, code) })
		return err
	})
	return next, err
}

// confirm chạy check rồi nâng phiên trong cùng transaction. check báo có phải vào bằng mã dự phòng hay không.
func (s *Service) confirm(ctx context.Context, token string, u User, ip string, check func(tx pgx.Tx) (recovery bool, err error)) (next string, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		recovery, err := check(tx)
		if err != nil {
			return err
		}
		if next, err = elevate(ctx, tx, token); err != nil {
			return err
		}
		if recovery {
			if err := audit.Write(ctx, tx, u.Actor(), 0, "user.recovery_code", u.Email, ip); err != nil {
				return err
			}
		}
		if u.ConfirmedAt != nil {
			return nil
		}
		return audit.Write(ctx, tx, u.Actor(), 0, "user.login", u.Email, ip)
	})
	return next, err
}

// ResetTOTP gỡ xác thực hai bước và mọi passkey khi người dùng mất điện thoại; lần đăng nhập sau phải thiết lập lại.
func (s *Service) ResetTOTP(ctx context.Context, by audit.Actor, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var email string
		err := tx.QueryRow(ctx, `UPDATE admin_users SET totp_enabled=false, totp_secret='', totp_last_step=0 WHERE id=$1 RETURNING email`, id).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Không có tài khoản này.")
		}
		if err != nil {
			return err
		}
		foreign, err := s.guard(ctx, tx, by, id, email)
		if err != nil {
			return err
		}
		if foreign { // người vận hành có thể biết mật khẩu cũ từ lúc tạo tài khoản
			if _, err := tx.Exec(ctx, `UPDATE admin_users SET password_hash=$2 WHERE id=$1`, id, hashPassword(rand.Text())); err != nil {
				return err
			}
			if err := s.sendLink(ctx, tx, id, email); err != nil {
				return err
			}
		}
		for _, q := range []string{`DELETE FROM recovery_codes WHERE user_id=$1`, `DELETE FROM passkeys WHERE user_id=$1`, `DELETE FROM admin_sessions WHERE user_id=$1`} {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, by, 0, "user.totp_reset", email, "")
	})
}

func (s *Service) UserID(ctx context.Context, email string) (id int64, err error) {
	err = s.db.QueryRow(ctx, `SELECT id FROM admin_users WHERE email=lower($1)`, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = Error("Không có tài khoản này.")
	}
	return id, err
}

// RotateKeys mã hoá lại khoá xác thực hai bước bằng khoá chính đang hoạt động.
func RotateKeys(ctx context.Context, tx pgx.Tx, keys *secret.Keyring, dryRun bool) (n int, err error) {
	rows, _ := tx.Query(ctx, `SELECT id, totp_secret FROM admin_users WHERE totp_secret <> '' ORDER BY id FOR UPDATE`)
	type row struct {
		ID  int64
		Enc string
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	for _, r := range all {
		enc, changed, err := keys.Reseal(r.Enc, totpAAD(r.ID))
		if err != nil {
			return n, fmt.Errorf("khoá hai bước của tài khoản %d: %w", r.ID, err)
		}
		if !changed {
			continue
		}
		if n++; dryRun {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE admin_users SET totp_secret=$2 WHERE id=$1`, r.ID, enc); err != nil {
			return n, err
		}
	}
	return n, err
}
