package safehttp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestPublic(t *testing.T) {
	for ip, want := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false,
		"192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false, "::ffff:127.0.0.1": false, "::ffff:169.254.169.254": false,
		"fd00::1": false, "fe80::1": false, "64:ff9b::7f00:1": false, "224.0.0.1": false, "255.255.255.255": false} {
		if got := Public(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
}

func TestOnlyPublic(t *testing.T) {
	for address, ok := range map[string]bool{"8.8.8.8:443": true, "[2606:4700::1111]:443": true, "10.0.0.1:443": false, "[::1]:80": false, "ten-mien:443": false, "": false} {
		if err := onlyPublic("tcp", address, nil); (err == nil) != ok || err != nil && !errors.Is(err, ErrBlocked) {
			t.Errorf("%q: %v", address, err)
		}
	}
}

func TestClient(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/tiep", http.StatusFound)
	}))
	defer srv.Close()
	if _, err := Client(time.Second, false).Get(srv.URL); !errors.Is(err, ErrBlocked) || hits != 0 {
		t.Error("gọi được địa chỉ nội bộ", err, hits)
	}
	res, err := Client(time.Second, true).Get(srv.URL)
	if err != nil || res.StatusCode != http.StatusFound || hits != 1 {
		t.Error("đã đi theo redirect", err, hits)
	}
}
