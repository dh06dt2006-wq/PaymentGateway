// Package store mở kết nối PostgreSQL và chạy migration.
package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

const migrationLock = 7241390011

func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	db, err := Pool(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := migrate(System(ctx), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migration: %w", err)
	}
	return db, nil
}

func names() ([]string, error) { return fs.Glob(migrations, "migrations/*.sql") } // đã sắp xếp theo tên

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func diff(ctx context.Context, db querier, names []string) (pending, unknown []string, err error) {
	rows, _ := db.Query(ctx, `SELECT name FROM schema_migrations ORDER BY name`)
	done, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		if !slices.Contains(done, n) {
			pending = append(pending, n)
		}
	}
	for _, n := range done {
		if !slices.Contains(names, n) {
			unknown = append(unknown, n)
		}
	}
	return pending, unknown, nil
}

// Status cho biết các bước nâng cấp chưa chạy, và các bước database đã có mà bản này không biết.
func Status(ctx context.Context, db querier) (pending, unknown []string, err error) {
	all, err := names()
	if err != nil {
		return nil, nil, err
	}
	var fresh bool
	rows, _ := db.Query(ctx, `SELECT to_regclass('schema_migrations') IS NULL`)
	if fresh, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool]); err != nil || fresh {
		return all, nil, err
	}
	return diff(ctx, db, all)
}

func migrate(ctx context.Context, db *pgxpool.Pool) error {
	names, err := names()
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// Khoá để nhiều bản khởi động cùng lúc không chạy trùng.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(migrationLock)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations
			(name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		pending, unknown, err := diff(ctx, tx, names)
		if err != nil {
			return err
		}
		if len(unknown) > 0 { // chạy tiếp thì bản cũ có thể ghi sai vào cấu trúc nó không biết
			return fmt.Errorf("database đã được nâng cấp bởi bản mới hơn (có %s). Hãy chạy đúng bản đó, hoặc khôi phục bản sao lưu lấy trước khi nâng cấp", unknown[len(unknown)-1])
		}
		for _, name := range pending {
			sql, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name); err != nil {
				return err
			}
		}
		return nil
	})
}
