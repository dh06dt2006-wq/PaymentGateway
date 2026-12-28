package testdb

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// MerchantTables trả mọi bảng có cột merchant_id, để bảng thêm sau này tự được kiểm tra.
func MerchantTables(t *testing.T, db *pgxpool.Pool) []string {
	t.Helper()
	rows, _ := db.Query(t.Context(), `SELECT table_name::text FROM information_schema.columns WHERE table_schema='public' AND column_name='merchant_id' ORDER BY 1`)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) < 15 {
		t.Fatal(names, err)
	}
	return names
}

// Snapshot trả dấu vân tay từng bảng của một merchant. So trước và sau để biết có ai động vào không.
func Snapshot(t *testing.T, db *pgxpool.Pool, merchantID int64) map[string]string {
	t.Helper()
	ctx := store.System(context.WithoutCancel(t.Context()))
	out := map[string]string{}
	read := func(name, where string) {
		var sum string
		if err := db.QueryRow(ctx, `SELECT coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)),'') FROM `+name+` x WHERE `+where+`=$1`, merchantID).Scan(&sum); err != nil {
			t.Fatal(name, err)
		}
		out[name] = sum
	}
	for _, name := range MerchantTables(t, db) {
		read(name, "merchant_id")
	}
	read("merchants", "id")
	return out
}
