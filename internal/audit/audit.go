// Package audit ghi nhật ký thao tác quản trị. Không bao giờ ghi giá trị bí mật.
package audit

import (
	"context"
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
	return err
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
