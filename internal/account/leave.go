package account

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RemoveAll gỡ mọi thành viên của một merchant sắp đóng. Tài khoản không còn merchant nào thì ẩn danh: nhật ký vẫn trỏ
// tới nó nên không xoá dòng được. keepMark giữ dấu vết hộp thư để người đó không tự mở cửa hàng khác.
func RemoveAll(ctx context.Context, tx pgx.Tx, merchantID int64, keepMark bool) error {
	rows, _ := tx.Query(ctx, `DELETE FROM merchant_users WHERE merchant_id=$1 RETURNING user_id`, merchantID)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	type user struct {
		ID    int64
		Email string
	}
	rows, _ = tx.Query(ctx, `SELECT id, email FROM admin_users u WHERE id=ANY($1) AND NOT is_platform_admin AND NOT EXISTS (SELECT 1 FROM merchant_users mu WHERE mu.user_id=u.id) ORDER BY id FOR UPDATE`, ids)
	alone, err := pgx.CollectRows(rows, pgx.RowToStructByPos[user])
	if err != nil {
		return err
	}
	ids = nil
	var boxes [][]byte
	for _, u := range alone {
		ids, boxes = append(ids, u.ID), append(boxes, mailbox(u.Email))
	}
	for _, q := range []string{
		`DELETE FROM admin_sessions WHERE user_id=ANY($1)`, `DELETE FROM recovery_codes WHERE user_id=ANY($1)`,
		`DELETE FROM passkeys WHERE user_id=ANY($1)`, `DELETE FROM password_links WHERE user_id=ANY($1)`,
		`UPDATE admin_users SET email='da-xoa-' || id || '@deleted.invalid', password_hash='', totp_secret='', totp_enabled=false, enabled=false WHERE id=ANY($1)`,
	} {
		if _, err := tx.Exec(ctx, q, ids); err != nil {
			return err
		}
	}
	if keepMark {
		return nil
	}
	_, err = tx.Exec(ctx, `DELETE FROM signups WHERE mailbox=ANY($1)`, boxes)
	return err
}
