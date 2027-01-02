package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func TestRefusesNewerDatabase(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	url := db.Config().ConnString()
	if p, u, err := store.Status(ctx, db); err != nil || len(p)+len(u) != 0 {
		t.Error(p, u, err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ('migrations/9999_tuong_lai.sql')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, url); err == nil || !strings.Contains(err.Error(), "bản mới hơn") {
		t.Error("bản cũ không được chạy trên database của bản mới", err)
	}
}

// Nâng cấp bị ngắt ở bất kỳ bước nào cũng không để lại nửa chừng: chạy lại là xong.
func TestInterruptedUpgrade(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	url, trace := db.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = db.Config().ConnConfig.Tracer }
	for _, q := range []string{`DROP SCHEMA public CASCADE`, `CREATE SCHEMA public`} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fresh, _, err := store.Status(ctx, db)
	if err != nil || len(fresh) < 20 {
		t.Fatal(fresh, err)
	}
	if _, err := db.Exec(ctx, `CREATE TABLE schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	clean := ctx
	testdb.Retry(t, ctx, func(ctx context.Context) error {
		if p, _, err := store.Status(clean, db); err == nil && len(p) != len(fresh) {
			t.Fatal("bước hỏng vẫn được ghi là đã xong", len(p))
		}
		again, err := store.Open(ctx, url, trace)
		if err == nil {
			again.Close()
		}
		return err
	})
	if p, u, err := store.Status(ctx, db); err != nil || len(p)+len(u) != 0 {
		t.Error(p, u, err)
	}
}

func TestPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := store.Open(ctx, "postgres://%zz"); err == nil {
		t.Error("địa chỉ sai phải báo")
	}
	db := testdb.New(t)
	one, err := store.Pool(ctx, db.Config().ConnString(), func(c *pgxpool.Config) { c.MaxConns = 1 })
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	pid := 0
	if err := one.QueryRow(store.System(ctx), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `SELECT pg_terminate_backend($1, 5000)`, pid); err != nil {
		t.Fatal(err)
	}
	// Kết nối chết đúng lúc đổi phạm vi: yêu cầu này lỗi, không được chạy với phạm vi cũ; yêu cầu sau có kết nối mới.
	if _, err := one.Exec(store.Merchant(ctx, 1), `SELECT 1`); err == nil {
		t.Error("phải báo lỗi")
	}
	var scope string
	if err := one.QueryRow(store.Merchant(ctx, 1), `SELECT current_setting('pgw.merchant')`).Scan(&scope); err != nil || scope != "1" {
		t.Error(scope, err)
	}
}
