package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
)

func options(mockPay http.Handler) Options {
	return Options{Limits: config.Limits{PerIP: 30, PerKey: 20, PerMerchant: 50}, Public: true, MockPay: mockPay}
}

func TestRolesAndReadiness(t *testing.T) {
	e := setup(t)
	admin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(299) })
	var down error
	ready := func(context.Context) error { return down }
	get := func(o Options, path string) int {
		o.Ready = ready
		w := httptest.NewRecorder()
		Handler(e.svc, slog.New(slog.DiscardHandler), o).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code
	}
	public, adminOnly, worker := options(nil), Options{Admin: admin}, Options{}
	for _, c := range []struct {
		name string
		o    Options
		path string
		want int
	}{
		{"public", public, "/api/v1/payments", 401}, {"public", public, "/admin/", 404}, {"public", public, "/readyz", 200},
		{"admin", adminOnly, "/admin/", 299}, {"admin", adminOnly, "/api/v1/payments", 404}, {"admin", adminOnly, "/pay/x", 404},
		{"worker", worker, "/healthz", 200}, {"worker", worker, "/readyz", 200}, {"worker", worker, "/admin/", 404}, {"worker", worker, "/api/v1/payments", 404},
	} {
		if got := get(c.o, c.path); got != c.want {
			t.Errorf("%s %s: %d, muốn %d", c.name, c.path, got, c.want)
		}
	}
	down = errors.New("mất database")
	if get(worker, "/readyz") != 503 || get(worker, "/healthz") != 200 {
		t.Error("mất database: chưa sẵn sàng nhưng tiến trình vẫn sống")
	}

	// Hai bản chia đôi giới hạn: mỗi bản cho dồn 105 trong 210 yêu cầu của một IP.
	o := public
	o.Limits.Replicas = 2
	h := Handler(e.svc, slog.New(slog.DiscardHandler), o)
	passed := 0
	for range 150 {
		r := httptest.NewRequest("GET", "/pay/khong-co", nil)
		r.RemoteAddr = "198.51.100.9:1"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 404 {
			passed++
		}
	}
	if passed < 105 || passed > 135 {
		t.Error("số yêu cầu qua được", passed)
	}
}
