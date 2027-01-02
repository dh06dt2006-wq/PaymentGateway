// Package testdb tạo database PostgreSQL riêng cho từng test.
package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// New bỏ qua test nếu thiếu TEST_DATABASE_URL.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("đặt TEST_DATABASE_URL để chạy test tích hợp")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("pgw_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	// Chạy bằng tài khoản thường như khi triển khai: superuser bỏ qua lớp ngăn cách merchant trong database.
	if _, err := admin.Exec(ctx, `DO $$ BEGIN CREATE ROLE pgw_test LOGIN; EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER pgw_test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP DATABASE "+name)
		admin.Close(ctx)
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path, u.User = "/"+name, url.User("pgw_test")
	db, err := store.Open(ctx, u.String(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = tracer{} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}
