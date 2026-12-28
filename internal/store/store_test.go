package store_test

import (
	"context"
	"strings"
	"testing"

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
