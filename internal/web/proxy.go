package web

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// TrustProxies thay RemoteAddr bằng IP thật của khách khi yêu cầu đến từ reverse proxy đã khai.
// Đọc X-Forwarded-For từ phải sang, dừng ở địa chỉ đầu tiên không phải proxy của mình: phần
// bên trái do khách tự ghi được.
func TrustProxies(trusted []netip.Prefix, next http.Handler) http.Handler {
	ours := func(ip netip.Addr) bool {
		return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(ip) })
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip, err := netip.ParseAddr(clientIP(r)); err == nil && ours(ip) {
			hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
			for _, h := range slices.Backward(hops) {
				hop, err := netip.ParseAddr(strings.TrimSpace(h))
				if err != nil {
					break
				}
				if ip = hop.Unmap(); !ours(ip) {
					break
				}
			}
			r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}
