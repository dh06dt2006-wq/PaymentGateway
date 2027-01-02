package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// providerShop dựng một merchant chỉ có kênh "main" của cổng p.
func providerShop(t *testing.T, p gateway.Provider, currency string, config map[string]string) *merchant {
	t.Helper()
	ctx := store.System(context.Background())
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	db := testdb.New(t)
	keys, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	svc := payment.New(db, gateway.NewRegistry(p), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: p.Info().Code, Currency: currency, MinAmount: 1000, MaxAmount: 1_000_000, Config: config})
	if err != nil {
		t.Fatal(err)
	}
	return &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
}
