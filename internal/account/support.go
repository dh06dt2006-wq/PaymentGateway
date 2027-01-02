package account

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

// Support là lần merchant cho người vận hành nền tảng vào xem giúp.
type Support struct {
	Role      Role
	GrantedBy string
	ExpiresAt time.Time
}

// SupportHours là các thời hạn chọn được.
var SupportHours = []int{1, 4, 24, 72}

// GrantSupport cho người vận hành nền tảng vào merchant trong số giờ đã chọn. Quyền Quản trị thì không cho được:
// cấu hình cổng, API key và thành viên chỉ người của merchant thấy.
func (s *Service) GrantSupport(ctx context.Context, by audit.Actor, merchantID int64, role Role, hours int) error {
	if role != Viewer && role != Operator {
		return Error("Chỉ cho hỗ trợ được với quyền Người xem hoặc Vận hành.")
	}
	ok := false
	for _, h := range SupportHours {
		ok = ok || h == hours
	}
	if !ok {
		return Error("Thời hạn không hợp lệ.")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE support_grants SET revoked_at=now() WHERE merchant_id=$1 AND revoked_at IS NULL`, merchantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO support_grants (merchant_id, role, granted_by, expires_at) VALUES ($1,$2,$3, now() + make_interval(hours => $4))`,
			merchantID, string(role), by.Name, hours); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "support.grant", string(role), fmt.Sprintf("%d giờ", hours))
	})
}

// RevokeSupport đóng quyền hỗ trợ ngay.
func (s *Service) RevokeSupport(ctx context.Context, by audit.Actor, merchantID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE support_grants SET revoked_at=now() WHERE merchant_id=$1 AND revoked_at IS NULL`, merchantID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "support.revoke", "", "")
	})
}

// ActiveSupport trả quyền hỗ trợ còn hạn, nil nếu không có.
func (s *Service) ActiveSupport(ctx context.Context, merchantID int64) (*Support, error) {
	var g Support
	err := s.db.QueryRow(ctx, `SELECT role, granted_by, expires_at FROM support_grants WHERE merchant_id=$1 AND revoked_at IS NULL AND expires_at > now()`, merchantID).
		Scan(&g.Role, &g.GrantedBy, &g.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &g, err
}

// LogSupport ghi lại từng trang người hỗ trợ mở. Không ghi được thì không cho xem.
func (s *Service) LogSupport(ctx context.Context, by audit.Actor, merchantID int64, method, path string) error {
	return audit.Write(ctx, s.db, by, merchantID, "support.access", path, method)
}

const passwordLinkTTL = 24 * time.Hour

// UseLinks bật gửi link tự đặt mật khẩu qua email; adminURL là địa chỉ trang quản trị.
func (s *Service) UseLinks(adminURL string) { s.linkBase = adminURL }

// Links cho biết máy chủ gửi được link đặt mật khẩu hay không.
func (s *Service) Links() bool { return s.linkBase != "" }

// sendLink vô hiệu mật khẩu đang có và gửi link đặt mật khẩu mới cho chính chủ.
func (s *Service) sendLink(ctx context.Context, tx pgx.Tx, id int64, email string) error {
	token := rand.Text() + rand.Text()
	if _, err := tx.Exec(ctx, `INSERT INTO password_links (user_id, token_hash, expires_at) VALUES ($1,$2, now() + make_interval(secs => $3))
		ON CONFLICT (user_id) DO UPDATE SET token_hash=excluded.token_hash, expires_at=excluded.expires_at`, id, hashToken(token), passwordLinkTTL.Seconds()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO mails (recipient, subject, body) VALUES ($1,'Đặt mật khẩu cho trang quản trị thanh toán',$2)`, email,
		"Mở link này để tự đặt mật khẩu. Link dùng được một lần, trong 24 giờ:\n\n"+s.linkBase+"/admin/set-password?token="+token+
			"\n\nNgười vận hành không biết mật khẩu của bạn và không bao giờ hỏi. Nếu bạn không chờ email này, hãy bỏ qua.")
	return err
}

const errPasswordLink = Error("Link không đúng, đã dùng hoặc đã hết hạn. Nhờ người vận hành gửi link mới.")

// LinkEmail trả email của tài khoản mà link đang mở.
func (s *Service) LinkEmail(ctx context.Context, token string) (email string, err error) {
	err = s.db.QueryRow(ctx, `SELECT u.email FROM password_links l JOIN admin_users u ON u.id=l.user_id WHERE l.token_hash=$1 AND l.expires_at > now() AND u.enabled`, hashToken(token)).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errPasswordLink
	}
	return email, err
}

// SetPassword đặt mật khẩu bằng link. Xác thực hai bước vẫn giữ nguyên nên chỉ có link thì chưa vào được.
func (s *Service) SetPassword(ctx context.Context, token, password string) error {
	if err := checkPassword(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int64
		var email string
		err := tx.QueryRow(ctx, `DELETE FROM password_links l USING admin_users u WHERE l.token_hash=$1 AND l.expires_at > now() AND u.id=l.user_id AND u.enabled RETURNING u.id, u.email`, hashToken(token)).Scan(&id, &email)
		if errors.Is(err, pgx.ErrNoRows) {
			return errPasswordLink
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE admin_users SET password_hash=$2 WHERE id=$1`, id, hash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Actor{UserID: id, Name: email}, 0, "user.change_password", email, "qua link")
	})
}

// guard kiểm tra người vận hành by có được tự tay đổi cách đăng nhập của tài khoản id hay không. Người biết mật khẩu
// mới và gỡ được hai bước của ai là vào được bằng danh nghĩa người đó, nên với người của merchant mà by không quản trị
// thì chỉ được gửi link cho chính chủ. Mỗi merchant liên quan đều được ghi nhật ký và báo.
func (s *Service) guard(ctx context.Context, tx pgx.Tx, by audit.Actor, id int64, email string) (foreign bool, err error) {
	if by.UserID == id {
		return false, nil
	}
	rows, _ := tx.Query(ctx, `SELECT t.merchant_id, $2::bigint <> 0 AND NOT EXISTS (SELECT 1 FROM merchant_users b WHERE b.merchant_id=t.merchant_id AND b.user_id=$2 AND b.role='admin')
		FROM merchant_users t WHERE t.user_id=$1`, id, by.UserID)
	type row struct {
		MerchantID int64
		Foreign    bool
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return false, err
	}
	for _, r := range all {
		foreign = foreign || r.Foreign
		if err := audit.Write(ctx, tx, by, r.MerchantID, "member.login_reset", email, ""); err != nil {
			return false, err
		}
	}
	if foreign && s.linkBase == "" {
		return true, Error("Người này thuộc merchant mà bạn không quản trị, nên chỉ được gửi link cho chính họ. Cấu hình SMTP_URL, hoặc chạy reset-password, reset-2fa trên máy chủ.")
	}
	return foreign, nil
}
