package account

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn/softkey"
)

func init() { hashCost = bcrypt.MinCost }

const pass = "mat-khau-rat-dai"

type bench struct {
	*testing.T
	*Service
	ctx context.Context
}

func newBench(t *testing.T) *bench {
	s := New(testdb.New(t), ring(t, "k1"))
	s.UseLinks("https://admin.example")
	s.UsePasskeys("https://admin.example")
	return &bench{t, s, store.System(context.Background())}
}

// ring trả bộ khoá cố định gồm các khoá chính có tên đã cho; tên đầu là khoá đang dùng.
func ring(t *testing.T, ids ...string) *secret.Keyring {
	t.Helper()
	var parts []string
	for _, id := range ids {
		parts = append(parts, id+":"+base64.StdEncoding.EncodeToString([]byte(strings.Repeat(id, 16))))
	}
	k, err := secret.ParseKeyring(strings.Join(parts, ","))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sql(q string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.ctx, q, args...)
	b.must(err)
}

func (b *bench) val(q string, args ...any) (v string) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `SELECT coalesce((`+q+`)::text,'')`, args...).Scan(&v))
	return v
}

func (b *bench) retry(do func(ctx context.Context) error) {
	b.Helper()
	testdb.Retry(b, b.ctx, func(ctx context.Context) error {
		b.sql(`DELETE FROM login_failures`) // lần hỏng vì database cũng bị đếm là một lần sai
		return do(ctx)
	})
}

// refused đòi đúng câu từ chối cho người dùng, không phải lỗi máy chủ.
func (b *bench) refused(err error, want string) {
	b.Helper()
	var e Error
	if !errors.As(err, &e) || !strings.Contains(e.Error(), want) {
		b.Errorf("%v, muốn %q", err, want)
	}
}

// user tạo một tài khoản dùng mật khẩu pass.
func (b *bench) user(email string, platform bool) User {
	b.Helper()
	_, err := b.CreateUser(b.ctx, audit.CLI, email, platform)
	b.must(err)
	u := User{Email: email, IsPlatformAdmin: platform, Enabled: true}
	u.ID, err = b.UserID(b.ctx, email)
	b.must(err)
	b.sql(`UPDATE admin_users SET password_hash=$2 WHERE id=$1`, u.ID, hashPassword(pass))
	return u
}

func (b *bench) shop(code string, members ...User) (id int64) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `INSERT INTO merchants (code, name) VALUES ($1,$1) RETURNING id`, code).Scan(&id))
	for _, u := range members {
		b.sql(`INSERT INTO merchant_users (merchant_id, user_id, role) VALUES ($1,$2,'admin')`, id, u.ID)
	}
	return id
}

func (b *bench) login(u User) string {
	b.Helper()
	token, err := b.Login(b.ctx, u.Email, pass, "1.1.1.1")
	b.must(err)
	return token
}

// mailed trả mã trong link của thư mới nhất gửi tới email.
func (b *bench) mailed(email string) string {
	b.Helper()
	_, token, ok := strings.Cut(b.val(`SELECT body FROM mails WHERE recipient=$1 ORDER BY id DESC LIMIT 1`, email), "token=")
	if !ok {
		b.Fatal("không có link trong thư")
	}
	token, _, _ = strings.Cut(token, "\n")
	token, _ = url.QueryUnescape(token)
	return token
}

// Mỗi việc được thử với từng truy vấn bị hỏng rồi làm lại: không lần nào để lại nửa chừng khiến lần sau không xong được.
func TestDatabaseFaults(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.Service
	p := SignupPolicy{TermsURL: "https://x.example/dk", DailyMax: 1000}

	// Cài đặt lần đầu.
	var token string
	b.retry(func(ctx context.Context) (err error) { token, err = s.NewSetupToken(ctx); return err })
	b.retry(func(ctx context.Context) error { return s.CheckSetup(ctx, token) })
	b.retry(func(ctx context.Context) error {
		return s.FinishSetup(ctx, token, "chu@x.vn", pass, func(pgx.Tx, audit.Actor) error { return nil })
	})
	boss := User{Email: "chu@x.vn", IsPlatformAdmin: true, Enabled: true}
	b.retry(func(ctx context.Context) (err error) { boss.ID, err = s.UserID(ctx, boss.Email); return err })

	// Tài khoản.
	b.retry(func(ctx context.Context) error {
		_, err := s.CreateUser(ctx, boss.Actor(), "an@x.vn", false)
		return err
	})
	an := User{Email: "an@x.vn", Enabled: true}
	an.ID, _ = s.UserID(b.ctx, an.Email)
	link := b.mailed(an.Email)
	b.retry(func(ctx context.Context) error { _, err := s.LinkEmail(ctx, link); return err })
	b.retry(func(ctx context.Context) error { return s.SetPassword(ctx, link, pass) })
	b.retry(func(ctx context.Context) error { _, err := s.ListUsers(ctx); return err })
	b.retry(func(ctx context.Context) error { return s.SetUserEnabled(ctx, boss.Actor(), an.ID, false) })
	b.retry(func(ctx context.Context) error { return s.SetUserEnabled(ctx, boss.Actor(), an.ID, true) })
	b.retry(func(ctx context.Context) error {
		b.sql(`DELETE FROM password_links`)
		return s.Forgot(ctx, an.Email, "1.1.1.1")
	})
	b.retry(func(ctx context.Context) error { return s.ChangePassword(ctx, an, pass, pass) })

	// Merchant và thành viên.
	shop := b.shop("s1", boss)
	b.retry(func(ctx context.Context) error { return s.SetMember(ctx, boss.Actor(), shop, an.Email, Admin) })
	b.retry(func(ctx context.Context) error { _, err := s.Members(ctx, shop); return err })
	b.retry(func(ctx context.Context) error { _, err := s.AllMerchants(ctx, boss); return err })
	b.retry(func(ctx context.Context) error { _, _, err := s.Access(ctx, an, "s1"); return err })
	b.retry(func(ctx context.Context) error { return s.RemoveMember(ctx, an.Actor(), shop, boss.ID) })
	b.retry(func(ctx context.Context) error { return s.GrantSupport(ctx, an.Actor(), shop, Viewer, 4) })
	b.retry(func(ctx context.Context) error { _, err := s.ActiveSupport(ctx, shop); return err })
	b.retry(func(ctx context.Context) error { return s.LogSupport(ctx, boss.Actor(), shop, "GET", "/x") })
	b.retry(func(ctx context.Context) error { return s.RevokeSupport(ctx, an.Actor(), shop) })

	// Đăng nhập hai bước.
	b.retry(func(ctx context.Context) (err error) {
		token, err = s.Login(ctx, an.Email, pass, "1.1.1.1")
		return err
	})
	b.retry(func(ctx context.Context) error { _, _, err := s.Session(ctx, token); return err })
	var sec string
	b.retry(func(ctx context.Context) (err error) { sec, err = s.StartTOTP(ctx, an); return err })
	b.retry(func(ctx context.Context) error {
		if again, err := s.StartTOTP(ctx, an); err != nil || again != sec {
			return errors.Join(err, errors.New("tải lại trang mà đổi khoá"))
		}
		return nil
	})
	var codes []string
	b.retry(func(ctx context.Context) error {
		b.sql(`UPDATE admin_users SET totp_enabled=false, totp_last_step=0`) // hỏng đúng lúc dọn số lần sai thì việc vẫn đã xong
		next, c, err := s.EnableTOTP(ctx, token, an, TOTP(sec, Step(time.Now())), "1.1.1.1")
		if err == nil {
			token, codes = next, c
		}
		return err
	})
	an.HasTOTP = true
	confirm := func(code func() string) {
		b.Helper()
		b.retry(func(ctx context.Context) error {
			b.sql(`UPDATE admin_users SET totp_last_step=0`)
			b.sql(`INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1,$2) ON CONFLICT DO NOTHING`, an.ID, hashToken(normalize(codes[0])))
			next, err := s.Confirm(ctx, token, an, code(), "1.1.1.1")
			if err == nil {
				token = next
			}
			return err
		})
	}
	confirm(func() string { return TOTP(sec, Step(time.Now())) })
	confirm(func() string { return codes[0] })

	// Passkey.
	key := softkey.New()
	ask := func() []byte {
		c, err := s.StartPasskey(b.ctx, token, an)
		b.must(err)
		return webauthn.Decode(c.Challenge)
	}
	b.retry(func(ctx context.Context) error { _, err := s.StartPasskey(ctx, token, an); return err })
	b.retry(func(ctx context.Context) error {
		return s.AddPasskey(ctx, token, an, "máy", key.Create(s.Site(), ask()))
	})
	b.retry(func(ctx context.Context) error {
		next, err := s.ConfirmPasskey(ctx, token, an, key.Get(s.Site(), ask()), "1.1.1.1")
		if err == nil {
			token = next
		}
		return err
	})
	var keys []Passkey
	b.retry(func(ctx context.Context) (err error) { keys, err = s.Passkeys(ctx, an.ID); return err })
	b.retry(func(ctx context.Context) error { return s.RemovePasskey(ctx, an, keys[0].ID) })
	b.retry(func(ctx context.Context) error { return s.Logout(ctx, token) })
	b.retry(func(ctx context.Context) error { _, err := s.ResetPassword(ctx, boss.Actor(), an.ID); return err })
	b.retry(func(ctx context.Context) error { return s.ResetTOTP(ctx, boss.Actor(), an.ID) })

	// Tự đăng ký.
	b.retry(func(ctx context.Context) error {
		return s.RequestSignup(ctx, p, Signup{Email: "moi@x.vn", Shop: "Mới"}, "1.1.1.1")
	})
	link = b.mailed("moi@x.vn")
	b.retry(func(ctx context.Context) error { _, err := s.PendingSignup(ctx, link); return err })
	open := func(code string) func(ctx context.Context, tx pgx.Tx) (int64, error) {
		return func(ctx context.Context, tx pgx.Tx) (id int64, err error) {
			err = tx.QueryRow(ctx, `INSERT INTO merchants (code, name) VALUES ($1,$1) RETURNING id`, code).Scan(&id)
			return id, err
		}
	}
	b.retry(func(ctx context.Context) error {
		_, err := s.FinishSignup(ctx, p, link, pass, func(ctx context.Context, tx pgx.Tx, _ audit.Actor, _ Signup) (int64, error) {
			return open("s2")(ctx, tx)
		})
		return err
	})
	moi := User{Email: "moi@x.vn", Enabled: true}
	moi.ID, _ = s.UserID(b.ctx, moi.Email)
	b.sql(`UPDATE merchants SET approved_at=now()`)
	b.retry(func(ctx context.Context) error {
		return s.AddShop(ctx, p, moi, func(ctx context.Context, tx pgx.Tx, _ audit.Actor) (int64, error) { return open("s3")(ctx, tx) })
	})

	// Đổi khoá chính và đóng cửa hàng.
	binh := b.user("binh@x.vn", false)
	_, err := s.StartTOTP(b.ctx, binh)
	b.must(err)
	both := ring(t, "k2", "k1")
	for _, dry := range []bool{true, false} {
		b.retry(func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
				if n, err := RotateKeys(ctx, tx, both, dry); err != nil || n != 1 {
					return errors.Join(err, errors.New("phải đổi đúng một khoá"))
				}
				return nil
			})
		})
	}
	s.keys = both
	if _, err := s.StartTOTP(b.ctx, binh); err != nil {
		t.Error("đổi khoá xong phải mở được", err)
	}
	b.retry(func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error { return RemoveAll(ctx, tx, shop, false) })
	})
}
