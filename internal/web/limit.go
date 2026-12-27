package web

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

var tooFast = &payment.Error{Code: payment.CodeRate, Message: "gọi quá nhanh, hãy thử lại sau giây lát"}

// limiter là giới hạn tốc độ kiểu thùng token, đếm trong bộ nhớ của từng tiến trình.
type limiter struct {
	rate, burst float64
	mu          sync.Mutex
	buckets     map[string]bucket
	swept       time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(rate, burst float64) *limiter {
	return &limiter{rate: rate, burst: burst, buckets: map[string]bucket{}, swept: time.Now()}
}

func (l *limiter) allow(key string) bool { return l.allowAt(key, time.Now()) }

func (l *limiter) allowAt(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	full := time.Duration(l.burst / l.rate * float64(time.Second))
	if now.Sub(l.swept) > full { // thùng đã đầy lại thì không cần nhớ
		for k, b := range l.buckets {
			if now.Sub(b.at) > full {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b.tokens = l.burst
	} else {
		b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	}
	b.at = now
	ok = b.tokens >= 1
	if ok {
		b.tokens--
	}
	l.buckets[key] = b
	return ok
}

// allowIP bỏ qua địa chỉ nội bộ: đó là proxy chưa khai trong TRUSTED_PROXIES, chặn nó là chặn mọi khách.
func (s *server) allowIP(r *http.Request) bool { return allowIP(s.perIP, r) }

func allowIP(l *limiter, r *http.Request) bool {
	ip, err := netip.ParseAddr(clientIP(r))
	if err != nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return true
	}
	key := ip.String()
	if ip.Is6() { // một máy thường có cả dải /64
		p, _ := ip.Prefix(64)
		key = p.String()
	}
	return l.allow(key)
}

// public giới hạn tốc độ cho các trang khách mở không cần đăng nhập.
func (s *server) public(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.allowIP(r) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Bạn thao tác quá nhanh, hãy thử lại sau giây lát.", http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}
