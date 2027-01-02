package account

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const signupTTL = 24 * time.Hour

// SignupPolicy bật cho người lạ tự mở cửa hàng.
type SignupPolicy struct {
	TermsURL string // địa chỉ bản điều khoản đang áp dụng
	DailyMax int    // số cửa hàng mới mỗi ngày cho cả hệ thống
}

// Signup là đơn đăng ký chờ xác minh email.
type Signup struct{ Email, Shop, Website, TermsURL string }

const (
	ErrSignupLink = Error("Link không đúng, đã dùng hoặc đã hết hạn. Hãy đăng ký lại để nhận link mới.")
	errSignupFull = Error("Hôm nay đã nhận đủ số cửa hàng mới. Hãy thử lại vào ngày mai.")
)

// mailbox gộp các cách viết của cùng một hộp thư, để một người không mở hàng loạt bằng ten+1@, ten+2@.
func mailbox(email string) []byte {
	name, domain, _ := strings.Cut(email, "@")
	name, _, _ = strings.Cut(name, "+")
	if domain == "gmail.com" || domain == "googlemail.com" {
		name, domain = strings.ReplaceAll(name, ".", ""), "gmail.com"
	}
	return hashToken("mailbox:" + name + "@" + domain)
}

// Network gộp địa chỉ IPv6 theo dải /64, vì một máy thường có cả dải.
func Network(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Unmap().Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return ip
}

// perNetwork giới hạn các việc gửi thư cho người chưa đăng nhập.
func (s *Service) perNetwork(ctx context.Context, kind, ip string) error {
	err := s.attempt(ctx, kind+Network(ip))
	if err == ErrTooMany {
		err = Error("Bạn đã gửi quá nhiều lần. Thử lại sau 15 phút.")
	}
	return err
}

// RequestSignup gửi link xác minh. Người gọi không biết được email đã có tài khoản hay chưa: cả hai trường hợp đều
// được trả lời như nhau, chỉ nội dung thư khác nhau.
func (s *Service) RequestSignup(ctx context.Context, p SignupPolicy, n Signup, ip string) error {
	email, err := cleanEmail(n.Email)
	if err != nil {
		return err
	}
	if err := s.perNetwork(ctx, "signup:", ip); err != nil {
		return err
	}
	box := mailbox(email)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockSignups(ctx, tx); err != nil {
			return err
		}
		var mine, day int
		var exists, used bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM signups WHERE mailbox=$1 AND used_at IS NULL AND created_at > now() - interval '1 day'),
			(SELECT count(*) FROM signups WHERE created_at > now() - interval '1 day'),
			EXISTS (SELECT 1 FROM admin_users WHERE email=$2), EXISTS (SELECT 1 FROM signups WHERE mailbox=$1 AND used_at IS NOT NULL)`, box, email).Scan(&mine, &day, &exists, &used); err != nil {
			return err
		}
		if day >= 10*p.DailyMax { // không để bị lợi dụng làm nơi gửi thư rác
			return errSignupFull
		}
		if mine >= 3 {
			return nil
		}
		token := rand.Text() + rand.Text()
		subject, body := "Xác minh email để mở cửa hàng", "Mở link này để đặt mật khẩu và hoàn tất mở cửa hàng. Link dùng được một lần, trong 24 giờ:\n\n"+s.linkBase+"/admin/signup/confirm?token="+token+
			"\n\nNếu bạn không đăng ký, hãy bỏ qua thư này."
		if exists || used {
			subject, body = "Email này đã có tài khoản", "Có người vừa đăng ký mở cửa hàng bằng hộp thư này, nhưng hộp thư đã có tài khoản.\n\nĐăng nhập: "+s.linkBase+"/admin/login\nQuên mật khẩu: "+s.linkBase+"/admin/forgot\n\nNếu không phải bạn, hãy bỏ qua thư này."
		}
		if _, err := tx.Exec(ctx, `INSERT INTO signups (mailbox, email, shop, website, terms_url, token_hash) VALUES ($1,$2,$3,$4,$5,$6)`, box, email, n.Shop, n.Website, p.TermsURL, hashToken(token)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO mails (recipient, subject, body) VALUES ($1,$2,$3)`, email, subject, body)
		return err
	})
}

// lockSignups xếp hàng mọi lượt đăng ký để đếm không bị lọt.
func lockSignups(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('signups'))`)
	return err
}

const pendingSignup = `SELECT id, email, shop, website, terms_url FROM signups WHERE token_hash=$1 AND used_at IS NULL AND created_at > now() - make_interval(secs => $2)`

// PendingSignup trả đơn mà link đang mở.
func (s *Service) PendingSignup(ctx context.Context, token string) (n Signup, err error) {
	var id int64
	err = s.db.QueryRow(ctx, pendingSignup, hashToken(token), signupTTL.Seconds()).Scan(&id, &n.Email, &n.Shop, &n.Website, &n.TermsURL)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSignupLink
	}
	return n, err
}

// openShops đếm số cửa hàng chưa duyệt mà người này đang quản trị.
const openShops = `SELECT count(*) FROM merchants m JOIN merchant_users mu ON mu.merchant_id=m.id AND mu.role='admin' WHERE mu.user_id=$1 AND m.approved_at IS NULL`

// shopQuota chặn mở quá số cửa hàng mỗi ngày của cả hệ thống.
func shopQuota(ctx context.Context, tx pgx.Tx, p SignupPolicy) error {
	if err := lockSignups(ctx, tx); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM merchants WHERE terms_accepted_at > now() - interval '1 day'`).Scan(&n); err != nil {
		return err
	}
	if n >= p.DailyMax {
		return errSignupFull
	}
	return nil
}

// FinishSignup tạo tài khoản sau khi người đăng ký mở link, rồi chạy open để tạo cửa hàng trong cùng transaction.
func (s *Service) FinishSignup(ctx context.Context, p SignupPolicy, token, password string, open func(ctx context.Context, tx pgx.Tx, by audit.Actor, n Signup) (merchantID int64, err error)) (email string, err error) {
	if err := checkPassword(password); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	ctx = store.System(ctx) // cửa hàng chưa có nên chưa có phạm vi nào hẹp hơn
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := shopQuota(ctx, tx, p); err != nil {
			return err
		}
		var id int64
		var n Signup
		err := tx.QueryRow(ctx, pendingSignup+` FOR UPDATE`, hashToken(token), signupTTL.Seconds()).Scan(&id, &n.Email, &n.Shop, &n.Website, &n.TermsURL)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSignupLink
		}
		if err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM admin_users WHERE email=$1) OR EXISTS (SELECT 1 FROM signups WHERE mailbox=$2 AND used_at IS NOT NULL)`, n.Email, mailbox(n.Email)).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return Error("Hộp thư này đã có tài khoản. Hãy đăng nhập.")
		}
		email = n.Email
		user, err := insertUser(ctx, tx, audit.Actor{Name: "tự đăng ký"}, email, hash, false)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE signups SET used_at=now(), email='', shop='', website='' WHERE id=$1`, id); err != nil {
			return err
		}
		by := audit.Actor{UserID: user, Name: email}
		merchantID, err := open(ctx, tx, by, n)
		if err != nil {
			return err
		}
		return AddOwner(ctx, tx, by, merchantID, email)
	})
	return email, err
}

// AddShop cho người đã có tài khoản mở thêm cửa hàng. Mỗi người chỉ có một cửa hàng chờ duyệt.
func (s *Service) AddShop(ctx context.Context, p SignupPolicy, u User, open func(ctx context.Context, tx pgx.Tx, by audit.Actor) (merchantID int64, err error)) error {
	ctx = store.System(ctx)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := shopQuota(ctx, tx, p); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, openShops, u.ID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return Error("Bạn đang có một cửa hàng chờ duyệt. Hãy chờ duyệt xong rồi mở thêm.")
		}
		merchantID, err := open(ctx, tx, u.Actor())
		if err != nil {
			return err
		}
		return AddOwner(ctx, tx, u.Actor(), merchantID, u.Email)
	})
}

// Forgot gửi link đặt lại mật khẩu cho chính chủ. Luôn trả lời như nhau dù email có tài khoản hay không.
func (s *Service) Forgot(ctx context.Context, email, ip string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if s.linkBase == "" {
		return Error("Máy chủ chưa gửi được email. Nhờ người vận hành đặt lại mật khẩu.")
	}
	if err := s.perNetwork(ctx, "forgot:", ip); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `SELECT id FROM admin_users u WHERE email=$1 AND enabled AND NOT EXISTS
			(SELECT 1 FROM password_links l WHERE l.user_id=u.id AND l.expires_at > now() + make_interval(secs => $2)) FOR UPDATE`, email, (passwordLinkTTL - 10*time.Minute).Seconds()).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) { // không có tài khoản, hoặc vừa gửi trong 10 phút
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.sendLink(ctx, tx, id, email); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Actor{Name: fmt.Sprintf("trang quên mật khẩu, %s", ip)}, 0, "user.forgot", email, "")
	})
}
