package account

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
)

// Mỗi việc bị từ chối đều nói đúng lý do và không đổi gì.
func TestRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s, ctx := b.Service, b.ctx
	an := b.user("an@x.vn", false)
	shop := b.shop("s1", an)
	ghost := User{ID: 999, Email: "ma@x.vn", HasTOTP: true}

	_, err := s.CreateUser(ctx, audit.CLI, "không phải email", false)
	b.refused(err, "Email không hợp lệ")
	_, err = s.CreateUser(ctx, audit.CLI, " AN@x.vn ", false)
	b.refused(err, "đã có tài khoản")
	_, err = s.UserID(ctx, ghost.Email)
	b.refused(err, "Không có tài khoản")
	_, err = s.ResetPassword(ctx, audit.CLI, ghost.ID)
	b.refused(err, "Không có tài khoản")
	b.refused(s.ResetTOTP(ctx, audit.CLI, ghost.ID), "Không có tài khoản")
	b.refused(s.SetMember(ctx, audit.CLI, shop, an.Email, "chủ"), "Vai trò không hợp lệ")
	if _, ok, err := s.Access(ctx, an, ""); ok || err != nil {
		t.Error("không có mã thì không vào đâu cả", err)
	}

	b.refused(s.ChangePassword(ctx, an, pass, "ngan"), "từ 12 đến 72")
	b.refused(s.ChangePassword(ctx, an, "mat-khau-sai", pass), "hiện tại không đúng")
	_, err = s.Login(ctx, ghost.Email, pass, "1.1.1.1")
	b.refused(err, string(ErrBadLogin))
	b.refused(s.SetPassword(ctx, "link-bia", pass), "Link không đúng")
	_, err = s.FinishSignup(ctx, SignupPolicy{DailyMax: 10}, "link-bia", pass, func(context.Context, pgx.Tx, audit.Actor, Signup) (int64, error) {
		t.Error("link sai mà vẫn mở cửa hàng")
		return 0, nil
	})
	b.refused(err, string(ErrSignupLink))

	// Phiên đã mất.
	_, err = s.StartPasskey(ctx, "phien-bia", an)
	b.refused(err, string(errSession))
	_, err = s.ConfirmPasskey(ctx, "phien-bia", an, webauthn.Response{}, "1.1.1.1")
	b.refused(err, string(errSession))

	// Hai bước.
	token := b.login(an)
	now := func(sec string) string {
		b.sql(`UPDATE admin_users SET totp_last_step=0`)
		return TOTP(sec, Step(time.Now()))
	}
	_, err = s.Confirm(ctx, token, an, "123456", "1.1.1.1")
	b.refused(err, "chưa bật xác thực hai bước")
	_, _, err = s.EnableTOTP(ctx, token, an, "ABCD-EFGH-IJKL-MNOP", "1.1.1.1")
	b.refused(err, string(errBadCode))
	_, _, err = s.EnableTOTP(ctx, token, an, "123456", "1.1.1.1") // chưa mở trang lấy khoá
	b.refused(err, string(errBadCode))
	sec, err := s.StartTOTP(ctx, an)
	b.must(err)
	_, _, err = s.EnableTOTP(ctx, "phien-bia", an, now(sec), "1.1.1.1")
	b.refused(err, string(errSession))
	_, _, err = s.EnableTOTP(ctx, token, an, now(sec), "1.1.1.1")
	b.must(err)
	_, _, err = s.EnableTOTP(ctx, token, an, now(sec), "1.1.1.1")
	b.refused(err, "đã bật xác thực hai bước")
	_, err = s.StartTOTP(ctx, an)
	b.refused(err, "đã bật xác thực hai bước")

	// Khoá trong database bị hỏng: không mã nào được nhận, và việc đổi khoá chính phải dừng lại.
	code := now(sec)
	b.sql(`UPDATE admin_users SET totp_secret='v1:k1:AAAA'`)
	an.HasTOTP = true
	if _, err := s.Confirm(ctx, token, an, code, "1.1.1.1"); err == nil {
		t.Error("khoá hỏng mà vẫn nhận mã")
	}
	err = pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error { _, err := RotateKeys(ctx, tx, s.keys, true); return err })
	if err == nil {
		t.Error("khoá hỏng mà lệnh kiểm tra không báo")
	}
	if got := TOTP("không phải base32", 1); got != "" {
		t.Error(got)
	}
}
