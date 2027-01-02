// Package audit ghi nhật ký thao tác quản trị. Không bao giờ ghi giá trị bí mật.
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Actor là người thực hiện. UserID bằng 0 khi chạy từ dòng lệnh.
type Actor struct {
	UserID int64
	Name   string
}

var CLI = Actor{Name: "cli"}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Write ghi một dòng; truyền transaction để nhật ký và thay đổi cùng commit.
// merchantID bằng 0 cho thao tác cấp nền tảng.
func Write(ctx context.Context, db execer, a Actor, merchantID int64, action, target, detail string) error {
	_, err := db.Exec(ctx, `INSERT INTO audit_logs (merchant_id, user_id, actor, action, target, detail)
		VALUES (nullif($1::bigint,0), nullif($2::bigint,0), $3,$4,$5,$6)`, merchantID, a.UserID, a.Name, action, target, detail)
	if err != nil {
		return err
	}
	what, ok := notices[action]
	if !ok {
		return nil
	}
	if action == "payment.disputed" || action == "refund.outside" { // việc phải làm nằm ở phần chi tiết
		target += " (" + detail + ")"
	}
	body := fmt.Sprintf("%s\nĐối tượng: %s\nNgười làm: %s\nLúc: %s (giờ Việt Nam)\n\nNếu bạn không biết về thay đổi này, hãy đăng nhập kiểm tra trang Nhật ký ngay.",
		what, target, a.Name, time.Now().In(time.FixedZone("ICT", 7*3600)).Format("02/01/2006 15:04:05"))
	// Thay đổi của merchant: báo mọi người có quyền Quản trị ở đó. Thay đổi tài khoản: báo chính chủ.
	_, err = db.Exec(ctx, `INSERT INTO mails (recipient, subject, body)
		SELECT u.email, $4 || coalesce(' (' || (SELECT name FROM merchants WHERE id=$1) || ')', ''), $5 FROM admin_users u
		WHERE u.enabled AND CASE WHEN $1 = 0 THEN u.email = $2 ELSE EXISTS (SELECT 1 FROM merchant_users mu WHERE mu.merchant_id=$1 AND mu.user_id=u.id AND mu.role=$3) END`,
		merchantID, target, "admin", what, body)
	return err
}

// notices là các thao tác được báo qua email khi máy chủ có cấu hình SMTP.
var notices = map[string]string{
	"channel.create": "Kênh thanh toán mới", "channel.update": "Kênh thanh toán bị sửa",
	"api_key.create": "API key mới", "api_key.revoke": "API key bị thu hồi", "connection.create": "Website mới được kết nối",
	"webhook.update": "URL webhook bị đổi", "webhook.replace_secret": "Khoá ký webhook bị đổi",
	"return_origins.set": "Tên miền quay về bị đổi", "credit_rule.set": "Quy tắc credit bị đổi", "credit_rule.remove": "Quy tắc credit ngừng dùng",
	"merchant.embed": "Quyền nhúng trang thanh toán bị đổi", "member.set": "Thành viên được thêm hoặc đổi quyền", "member.remove": "Thành viên bị gỡ", "member.login_reset": "Cách đăng nhập của một thành viên bị đặt lại",
	"customer.erase": "Dữ liệu của một khách đã bị ẩn danh", "privacy.retention": "Thời hạn giữ dữ liệu khách bị đổi",
	"support.grant": "Người vận hành được cho vào hỗ trợ", "payment.disputed": "Khách khiếu nại một khoản thanh toán", "refund.outside": "Một khoản được hoàn ở ngoài hệ thống",
	"merchant.export": "Toàn bộ dữ liệu của cửa hàng được tải về", "merchant.close": "Cửa hàng đang chờ đóng", "merchant.close_cancel": "Cửa hàng không đóng nữa",
	"merchant.close_waiting": "Cửa hàng chưa đóng được vì còn việc dở", "merchant.closed": "Cửa hàng đã đóng, key cổng đã xoá",
	"plan.paid": "Đã nhận phí, gói được cộng thêm thời gian", "plan.set": "Gói của cửa hàng được đổi",
	"merchant.approve": "Cửa hàng đã được duyệt", "merchant.hold": "Cửa hàng bị tạm khoá vì nhiều khách báo lừa đảo",
	"review.approve":      "Duyệt giao dịch lệch tiền",
	"user.reset_password": "Mật khẩu của bạn bị đặt lại", "user.change_password": "Mật khẩu của bạn đã đổi",
	"user.totp_enable": "Đã bật xác thực hai bước", "user.totp_reset": "Xác thực hai bước của bạn bị gỡ", "user.passkey_add": "Passkey mới được thêm vào tài khoản của bạn", "user.passkey_remove": "Một passkey của bạn bị gỡ", "user.recovery_code": "Mã dự phòng của bạn vừa được dùng để đăng nhập",
}

type Entry struct {
	ID                            int64
	Actor, Action, Target, Detail string
	CreatedAt                     time.Time
}

// List trả nhật ký mới nhất của một merchant (0: cấp nền tảng), trước dòng before nếu khác 0.
func List(ctx context.Context, db *pgxpool.Pool, merchantID, before int64, limit int) ([]Entry, error) {
	rows, err := db.Query(ctx, `SELECT id, actor, action, target, detail, created_at FROM audit_logs
		WHERE merchant_id IS NOT DISTINCT FROM nullif($1::bigint,0) AND ($2::bigint = 0 OR id < $2) ORDER BY id DESC LIMIT $3`,
		merchantID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}
