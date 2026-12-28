package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// S8: trang quản trị có tên miền riêng thì không lộ ra ở tên miền công khai, và ngược lại.
func TestAdminHost(t *testing.T) {
	o := options(nil)
	o.Admin = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "quản trị") })
	o.AdminHost = "quantri.example"
	h := Handler(nil, slog.New(slog.DiscardHandler), o)
	for _, c := range []struct {
		host, path string
		want       int
	}{
		{"quantri.example", "/admin/login", 200}, {"quantri.example:8443", "/admin/login", 200}, {"quantri.example", "/", 302}, {"quantri.example", "/pay/style.css", 404},
		{"quantri.example", "/api/v1/payments", 404}, {"pay.example", "/admin/login", 404}, {"pay.example", "/", 404}, {"pay.example", "/pay/style.css", 200},
		{"khac.example", "/admin/login", 404}, {"127.0.0.1", "/healthz", 200},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+c.host+c.path, nil))
		if w.Code != c.want {
			t.Errorf("%s%s: %d, muốn %d", c.host, c.path, w.Code, c.want)
		}
	}
}
