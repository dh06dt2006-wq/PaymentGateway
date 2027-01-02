package payment

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// Bảng hoặc cột thêm sau này phải được xếp: giao cho merchant, hoặc giữ lại kèm lý do.
func TestExportCoversEveryColumn(t *testing.T) {
	db := testdb.New(t)
	given := map[string][]string{}
	for _, e := range exported {
		given[e.table] = strings.Split(e.columns, ", ")
	}
	for _, table := range testdb.MerchantTables(t, db) {
		if withheld[table] != "" {
			if given[table] != nil {
				t.Error(table, "vừa giao vừa giữ")
			}
			continue
		}
		rows, _ := db.Query(t.Context(), `SELECT column_name::text FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name <> 'merchant_id'`, table)
		cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cols {
			if slices.Contains(given[table], c) == (withheld[table+"."+c] != "") {
				t.Errorf("%s.%s phải nằm ở đúng một trong exported và withheld", table, c)
			}
		}
	}
}
