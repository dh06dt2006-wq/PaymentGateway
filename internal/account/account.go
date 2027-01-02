// Package account quản lý người dùng quản trị, phiên đăng nhập và quyền theo merchant.
package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
)

const (
	SessionTTL  = 12 * time.Hour
	minPassword = 12
	maxPassword = 72 // giới hạn của bcrypt, tính theo byte
	maxFails    = 10
	failWindow  = 15 * time.Minute
)

// Error là lỗi có thể hiện nguyên văn cho người dùng.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrBadLogin = Error("Email hoặc mật khẩu không đúng.")
	ErrTooMany  = Error("Đăng nhập sai quá nhiều lần. Thử lại sau 15 phút.")
)

type Role string

const (
	Viewer   Role = "viewer"
	Operator Role = "operator"
	Admin    Role = "admin"
)

var rank = map[Role]int{Viewer: 1, Operator: 2, Admin: 3}

// Allows cho biết vai trò r có đủ quyền của need hay không.
func (r Role) Allows(need Role) bool { return rank[r] >= rank[need] && rank[need] > 0 }

type User struct {
	ID              int64
	Email           string
	IsPlatformAdmin bool
	Enabled         bool
	HasTOTP         bool
	Passkeys        int
	ConfirmedAt     *time.Time // lần nhập mã gần nhất của phiên này; nil: mới qua mật khẩu
}

func (u User) Actor() audit.Actor { return audit.Actor{UserID: u.ID, Name: u.Email} }

type Merchant struct {
	ID          int64
	Code, Name  string
	Enabled     bool
	Role        Role       // quyền của người đang xem
	SupportEnds *time.Time // khác nil: vào bằng quyền hỗ trợ tạm thời
	Pending     bool       // tự đăng ký, chưa được duyệt
	Asked       bool       // đang chờ duyệt và đã gửi lời xin
	Planned     bool       // có hạn mức theo gói
	ClosingAt   *time.Time // đang chờ đóng
	ClosedAt    *time.Time
}

type Service struct {
	db       *pgxpool.Pool
	keys     *secret.Keyring
	dummy    []byte
	site     webauthn.Site // nơi passkey dùng được
	linkBase string        // rỗng: không gửi được email, mật khẩu mới hiện cho người vận hành
}

func New(db *pgxpool.Pool, keys *secret.Keyring) *Service {
	h, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	return &Service{db: db, keys: keys, dummy: h}
}

func hashToken(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

func newPassword() (string, []byte, error) {
	p := rand.Text()
	h, err := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
	return p, h, err
}

func cleanEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return "", Error("Email không hợp lệ.")
	}
	return email, nil
}

func checkPassword(p string) error {
	if len(p) < minPassword || len(p) > maxPassword {
		return Error("Mật khẩu phải dài từ 12 đến 72 ký tự.")
	}
	return nil
}

func insertUser(ctx context.Context, tx pgx.Tx, by audit.Actor, email string, hash []byte, platform bool) (id int64, err error) {
	if err := tx.QueryRow(ctx, `INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ($1,$2,$3) RETURNING id`, email, hash, platform).Scan(&id); err != nil {
		return 0, err
	}
	detail := ""
	if platform {
		detail = "quản trị nền tảng"
	}
	return id, audit.Write(ctx, tx, by, 0, "user.create", email, detail)
}

// CreateUser tạo tài khoản. Gửi được email thì chính chủ tự đặt mật khẩu và hàm trả chuỗi rỗng;
// không thì trả mật khẩu ngẫu nhiên, đúng một lần.
func (s *Service) CreateUser(ctx context.Context, by audit.Actor, email string, platform bool) (string, error) {
	email, err := cleanEmail(email)
	if err != nil {
		return "", err
	}
	pw, hash, err := newPassword()
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		id, err := insertUser(ctx, tx, by, email, hash, platform)
		if err == nil && s.links(by) {
			pw, err = "", s.sendLink(ctx, tx, id, email)
		}
		return err
	})
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return "", Error("Email này đã có tài khoản.")
	}
	return pw, err
}

func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.Query(ctx, `SELECT id, email, is_platform_admin, enabled, totp_enabled, (SELECT count(*) FROM passkeys WHERE user_id=u.id AND rp_id=$1), NULL::timestamptz FROM admin_users u ORDER BY email`, s.site.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[User])
}

// links: lệnh trên máy chủ thì luôn trả mật khẩu tại chỗ.
func (s *Service) links(by audit.Actor) bool { return s.linkBase != "" && by.UserID != 0 }

// updateUser sửa một tài khoản, huỷ mọi phiên của tài khoản đó rồi chạy then.
func (s *Service) updateUser(ctx context.Context, by audit.Actor, id int64, action, set string, arg any, then func(tx pgx.Tx, email string) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var email string
		err := tx.QueryRow(ctx, `UPDATE admin_users SET `+set+`=$2 WHERE id=$1 RETURNING email`, id, arg).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Không có tài khoản này.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM admin_sessions WHERE user_id=$1`, id); err != nil {
			return err
		}
		if then != nil {
			if err := then(tx, email); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, by, 0, action, email, "")
	})
}

// ResetPassword vô hiệu mật khẩu đang có. Trả mật khẩu mới, hoặc chuỗi rỗng khi đã gửi link cho chính chủ.
func (s *Service) ResetPassword(ctx context.Context, by audit.Actor, id int64) (string, error) {
	pw, hash, err := newPassword()
	if err != nil {
		return "", err
	}
	err = s.updateUser(ctx, by, id, "user.reset_password", "password_hash", hash, func(tx pgx.Tx, email string) error {
		if _, err := s.guard(ctx, tx, by, id, email); err != nil || !s.links(by) {
			return err
		}
		pw = ""
		return s.sendLink(ctx, tx, id, email)
	})
	if err != nil {
		return "", err
	}
	return pw, nil
}

func (s *Service) SetUserEnabled(ctx context.Context, by audit.Actor, id int64, on bool) error {
	if id == by.UserID {
		return Error("Không thể tự khoá tài khoản của mình.")
	}
	action := "user.disable"
	if on {
		action = "user.enable"
	}
	return s.updateUser(ctx, by, id, action, "enabled", on, nil)
}

// ChangePassword đổi mật khẩu của chính người dùng và huỷ mọi phiên.
func (s *Service) ChangePassword(ctx context.Context, u User, old, new string) error {
	if err := checkPassword(new); err != nil {
		return err
	}
	key := "pw:" + u.Email
	if err := s.attempt(ctx, key); err != nil {
		return err
	}
	var hash []byte
	if err := s.db.QueryRow(ctx, `SELECT password_hash FROM admin_users WHERE id=$1`, u.ID).Scan(&hash); err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(old)) != nil {
		return Error("Mật khẩu hiện tại không đúng.")
	}
	if err := s.clear(ctx, key); err != nil {
		return err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(new), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.updateUser(ctx, u.Actor(), u.ID, "user.change_password", "password_hash", h, nil)
}

// attempt ghi trước một lần thử rồi mới cho kiểm tra mật khẩu hay mã. Ghi trước và khoá theo
// key để nhiều yêu cầu cùng lúc, kể cả tới nhiều bản, không cùng lọt qua giới hạn. Đúng thì gọi clear.
func (s *Service) attempt(ctx context.Context, key string) error {
	h := hashToken(key)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(h))); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM login_failures WHERE key_hash=$1 AND created_at > now() - make_interval(secs => $2)`, h, failWindow.Seconds()).Scan(&n); err != nil {
			return err
		}
		if n >= maxFails {
			return ErrTooMany
		}
		_, err := tx.Exec(ctx, `INSERT INTO login_failures (key_hash) VALUES ($1)`, h)
		return err
	})
}

func (s *Service) clear(ctx context.Context, key string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM login_failures WHERE key_hash=$1 OR created_at < now() - make_interval(secs => $2)`, hashToken(key), failWindow.Seconds())
	return err
}

// Login trả token của phiên chưa hoàn tất: còn phải nhập mã hai bước. Số lần sai đếm theo email + IP.
func (s *Service) Login(ctx context.Context, email, password, ip string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	key := email + "|" + ip
	if err := s.attempt(ctx, key); err != nil {
		return "", err
	}
	var u User
	var hash []byte
	err := s.db.QueryRow(ctx, `SELECT id, email, password_hash FROM admin_users WHERE email=$1 AND enabled`, email).Scan(&u.ID, &u.Email, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		hash = s.dummy // vẫn so sánh để thời gian phản hồi không lộ email có tồn tại
	} else if err != nil {
		return "", err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || u.ID == 0 {
		return "", ErrBadLogin
	}
	if err := s.clear(ctx, key); err != nil {
		return "", err
	}
	token := rand.Text() + rand.Text()
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM admin_sessions WHERE expires_at < now()`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO admin_sessions (token_hash, user_id, expires_at) VALUES ($1,$2,$3)`,
			hashToken(token), u.ID, time.Now().Add(pendingTTL))
		return err
	})
	return token, err
}

func (s *Service) Session(ctx context.Context, token string) (User, bool, error) {
	var u User
	err := s.db.QueryRow(ctx, `SELECT u.id, u.email, u.is_platform_admin, u.enabled, u.totp_enabled, (SELECT count(*) FROM passkeys WHERE user_id=u.id AND rp_id=$2), s.confirmed_at FROM admin_sessions s
		JOIN admin_users u ON u.id = s.user_id WHERE s.token_hash=$1 AND s.expires_at > now() AND u.enabled`,
		hashToken(token), s.site.ID).Scan(&u.ID, &u.Email, &u.IsPlatformAdmin, &u.Enabled, &u.HasTOTP, &u.Passkeys, &u.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM admin_sessions WHERE token_hash=$1`, hashToken(token))
	return err
}

// Merchants trả các merchant người dùng vào được: là thành viên, hoặc là quản trị nền tảng đang được cho vào hỗ trợ.
func (s *Service) Merchants(ctx context.Context, u User) ([]Merchant, error) {
	return s.merchants(ctx, u, "")
}

// Access trả merchant theo mã, ok=false khi không tồn tại hoặc không có quyền.
func (s *Service) Access(ctx context.Context, u User, code string) (Merchant, bool, error) {
	if code == "" {
		return Merchant{}, false, nil
	}
	ms, err := s.merchants(ctx, u, code)
	if err != nil || len(ms) == 0 {
		return Merchant{}, false, err
	}
	return ms[0], true, nil
}

const merchantFlags = `m.approved_at IS NULL, m.approved_at IS NULL AND m.review_requested_at IS NOT NULL, m.approved_at IS NULL OR m.plan_id IS NOT NULL, m.closing_at, m.closed_at`

func (s *Service) merchants(ctx context.Context, u User, code string) ([]Merchant, error) {
	rows, err := s.db.Query(store.System(ctx), `SELECT m.id, m.code, m.name, m.enabled, coalesce(mu.role, g.role), CASE WHEN mu.role IS NULL THEN g.expires_at END, `+merchantFlags+`
		FROM merchants m LEFT JOIN merchant_users mu ON mu.merchant_id = m.id AND mu.user_id = $1
		LEFT JOIN support_grants g ON $2 AND g.merchant_id = m.id AND g.revoked_at IS NULL AND g.expires_at > now()
		WHERE (mu.role IS NOT NULL OR g.role IS NOT NULL) AND ($3 = '' OR m.code = $3) ORDER BY m.name, m.id`, u.ID, u.IsPlatformAdmin, code)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Merchant])
}

// AllMerchants cho trang của người vận hành: thấy tên và bật tắt được, Role rỗng nếu không vào được.
func (s *Service) AllMerchants(ctx context.Context, u User) ([]Merchant, error) {
	mine, err := s.Merchants(ctx, u)
	if err != nil {
		return nil, err
	}
	rows, _ := s.db.Query(store.System(ctx), `SELECT id, code, name, enabled, '', NULL::timestamptz, `+merchantFlags+` FROM merchants m ORDER BY name, id`)
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Merchant])
	for i := range all {
		for _, m := range mine {
			if m.ID == all[i].ID {
				all[i] = m
			}
		}
	}
	return all, err
}

type Member struct {
	UserID int64
	Email  string
	Role   Role
}

func (s *Service) Members(ctx context.Context, merchantID int64) ([]Member, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id, u.email, mu.role FROM merchant_users mu JOIN admin_users u ON u.id = mu.user_id
		WHERE mu.merchant_id=$1 ORDER BY u.email`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
}

// SetMember thêm người dùng đã có tài khoản vào merchant, hoặc đổi vai trò.
func (s *Service) SetMember(ctx context.Context, by audit.Actor, merchantID int64, email string, role Role) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if rank[role] == 0 {
		return Error("Vai trò không hợp lệ.")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		check, err := hasAdmin(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO merchant_users (merchant_id, user_id, role)
			SELECT $1, id, $3 FROM admin_users WHERE email=$2
			ON CONFLICT (merchant_id, user_id) DO UPDATE SET role = EXCLUDED.role`, merchantID, email, string(role))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return Error("Chưa có tài khoản với email này. Nhờ quản trị nền tảng tạo tài khoản trước.")
		}
		if err := check(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "member.set", email, string(role))
	})
}

// hasAdmin khoá danh sách thành viên và trả hàm kiểm tra lại sau khi sửa: merchant đang có người quản trị thì
// phải luôn còn, vì không ai khác vào sửa cấu hình thay họ được.
func hasAdmin(ctx context.Context, tx pgx.Tx, merchantID int64) (check func() error, err error) {
	count := func() (n int, err error) {
		err = tx.QueryRow(ctx, `SELECT count(*) FROM merchant_users mu JOIN admin_users u ON u.id=mu.user_id WHERE mu.merchant_id=$1 AND mu.role='admin' AND u.enabled`, merchantID).Scan(&n)
		return n, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM merchants WHERE id=$1 FOR UPDATE`, merchantID); err != nil {
		return nil, err
	}
	before, err := count()
	return func() error {
		after, err := count()
		if err == nil && before > 0 && after == 0 {
			err = Error("Merchant phải còn ít nhất một người có quyền Quản trị.")
		}
		return err
	}, err
}

// AddOwner cho một tài khoản đã có quyền Quản trị ở merchant vừa tạo.
func AddOwner(ctx context.Context, tx pgx.Tx, by audit.Actor, merchantID int64, email string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO merchant_users (merchant_id, user_id, role) SELECT $1, id, 'admin' FROM admin_users WHERE email=lower(trim($2)) AND enabled`, merchantID, email)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return Error("Chưa có tài khoản với email này. Hãy tạo tài khoản cho họ trước.")
	}
	return audit.Write(ctx, tx, by, merchantID, "member.set", strings.ToLower(strings.TrimSpace(email)), string(Admin))
}

func (s *Service) RemoveMember(ctx context.Context, by audit.Actor, merchantID, userID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		check, err := hasAdmin(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		var email string
		err = tx.QueryRow(ctx, `DELETE FROM merchant_users mu USING admin_users u
			WHERE mu.merchant_id=$1 AND mu.user_id=$2 AND u.id = mu.user_id RETURNING u.email`, merchantID, userID).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Người này không còn là thành viên.")
		}
		if err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "member.remove", email, "")
	})
}
