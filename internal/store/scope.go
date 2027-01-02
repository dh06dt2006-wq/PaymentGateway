package store

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type scopeKey struct{}

const system = "*"

// Merchant giới hạn mọi truy vấn chạy với ctx này vào dữ liệu của một merchant. Database tự chặn phần còn lại,
// xem migrations/0016_row_security.sql.
func Merchant(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, scopeKey{}, strconv.FormatInt(id, 10))
}

// System cho truy vấn thấy mọi merchant. Chỉ dùng cho việc của cả hệ thống: tìm xem yêu cầu thuộc merchant nào,
// nhận việc ở tiến trình nền, lệnh trên máy chủ. Biết merchant rồi thì chuyển ngay sang Merchant.
func System(ctx context.Context) context.Context { return context.WithValue(ctx, scopeKey{}, system) }

// Pool mở kết nối mà không nâng cấp database. Truy vấn với ctx chưa có phạm vi sẽ không thấy dữ liệu của merchant nào.
func Pool(ctx context.Context, url string, tune ...func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	const key = "pgw.merchant"
	cfg.PrepareConn = func(ctx context.Context, c *pgx.Conn) (bool, error) {
		want, _ := ctx.Value(scopeKey{}).(string)
		if have, _ := c.PgConn().CustomData()[key].(string); have == want {
			return true, nil
		}
		if _, err := c.Exec(ctx, `SELECT set_config($1,$2,false)`, key, want); err != nil {
			return false, err
		}
		c.PgConn().CustomData()[key] = want
		return true, nil
	}
	for _, f := range tune {
		f(cfg)
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}
