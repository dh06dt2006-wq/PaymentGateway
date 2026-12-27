package account

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

const (
	SetupTTL = time.Hour
	setupKey = "setup_token"
)

const (
	ErrSetupDone = Error("Dịch vụ đã có tài khoản quản trị.")
	ErrSetupLink = Error("Link thiết lập không đúng hoặc đã hết hạn.")
)

// NewSetupToken tạo mã mở trang thiết lập lần đầu, thay mã cũ. Chỉ người chạy được lệnh trên máy chủ
// mới có mã, nên người lạ mở trang trước cũng không giành được quyền quản trị.
func (s *Service) NewSetupToken(ctx context.Context) (string, error) {
	token := rand.Text() + rand.Text()
	tag, err := s.db.Exec(ctx, `INSERT INTO system_state (key, value) SELECT $1, $2 WHERE NOT EXISTS (SELECT 1 FROM admin_users)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, setupKey, hex.EncodeToString(hashToken(token)))
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrSetupDone
	}
	return token, err
}

// CheckSetup báo lỗi nếu mã không dùng được nữa.
func (s *Service) CheckSetup(ctx context.Context, token string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return checkSetup(ctx, tx, token) })
}

func checkSetup(ctx context.Context, tx pgx.Tx, token string) error {
	var want string
	var fresh, taken bool
	err := tx.QueryRow(ctx, `SELECT value, updated_at > now() - make_interval(secs => $2), EXISTS (SELECT 1 FROM admin_users) FROM system_state WHERE key=$1 FOR UPDATE`,
		setupKey, SetupTTL.Seconds()).Scan(&want, &fresh, &taken)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSetupLink
	}
	if err != nil {
		return err
	}
	if !fresh || taken || subtle.ConstantTimeCompare([]byte(want), []byte(hex.EncodeToString(hashToken(token)))) != 1 {
		return ErrSetupLink
	}
	return nil
}

// FinishSetup tạo quản trị nền tảng đầu tiên rồi chạy then, tất cả trong một transaction. Mã chỉ dùng được một lần.
func (s *Service) FinishSetup(ctx context.Context, token, email, password string, then func(tx pgx.Tx, by audit.Actor) error) error {
	email, err := cleanEmail(email)
	if err != nil {
		return err
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := checkSetup(ctx, tx, token); err != nil {
			return err
		}
		id, err := insertUser(ctx, tx, audit.Actor{Name: "thiết lập lần đầu"}, email, hash, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM system_state WHERE key=$1`, setupKey); err != nil {
			return err
		}
		return then(tx, audit.Actor{UserID: id, Name: email})
	})
}

// HasKeyTail kiểm tra người cài có bản sao của khoá chính, xem secret.Keyring.HasTail.
func (s *Service) HasKeyTail(tail string) bool { return s.keys.HasTail(tail) }
