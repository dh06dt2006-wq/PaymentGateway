package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
)

const statusFresh = 15 * time.Second // trang ai cũng mở được nên không hỏi database theo từng lượt xem

// status phục vụ trang trạng thái và bản JSON của nó cho dịch vụ theo dõi bên ngoài.
type status struct {
	load func(context.Context) (ops.Status, error)
	log  *slog.Logger
	mu   sync.Mutex
	at   time.Time
	last ops.Status
	err  error
}

func (s *status) get(ctx context.Context) (ops.Status, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.at) > statusFresh {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if s.last, s.err = s.load(ctx); s.err != nil {
			s.log.Error("không đọc được trạng thái", "err", s.err)
			s.last = ops.Status{Parts: []ops.Part{{Name: "Trang thanh toán và API", Note: "Đang gián đoạn. Đừng yêu cầu khách trả lại khoản đã trả; kết quả sẽ được cập nhật khi hệ thống chạy lại."}}}
		}
		s.at = time.Now()
	}
	return s.last, s.at, s.err
}

func (s *status) page(w http.ResponseWriter, r *http.Request) {
	st, at, err := s.get(r.Context())
	h := w.Header()
	h.Set("Cache-Control", "max-age=15")
	h.Set("X-Content-Type-Options", "nosniff")
	code := http.StatusOK
	if err != nil {
		code = http.StatusServiceUnavailable
	}
	if strings.HasSuffix(r.URL.Path, ".json") {
		h.Set("Access-Control-Allow-Origin", "*")
		writeJSON(w, code, st)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	var b bytes.Buffer
	if err := statusPage.Execute(&b, struct {
		ops.Status
		At time.Time
	}{st, at}); err != nil {
		s.log.Error("dựng trang trạng thái lỗi", "err", err)
		http.Error(w, "lỗi", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(code)
	w.Write(b.Bytes())
}

var statusPage = template.Must(template.New("status.html").Funcs(template.FuncMap{"time": func(t time.Time) string {
	return t.In(time.FixedZone("ICT", 7*3600)).Format("15:04 02/01/2006")
}}).ParseFS(checkoutFiles, "status.html"))

// traffic đếm yêu cầu theo phần của dịch vụ, cho /metrics.
type traffic struct {
	mu sync.Mutex
	n  map[string]*count
}

type count struct {
	codes   map[string]int64
	buckets [len(slow)]int64
	total   int64
	seconds float64
}

var slow = [...]float64{0.1, 0.5, 1, 5}

// area gộp đường dẫn thành vài nhóm; đường dẫn thật có mã thanh toán và nhiều vô hạn.
func area(path string) string {
	for _, a := range [][2]string{{"/api/", "api"}, {"/pay/", "checkout"}, {"/l/", "checkout"}, {"/return/", "checkout"}, {"/webhooks/", "provider_webhook"}, {"/admin/", "admin"}} {
		if strings.HasPrefix(path, a[0]) {
			return a[1]
		}
	}
	return "other"
}

type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(code int) {
	if r.code == 0 && code >= 200 {
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (t *traffic) count(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := area(r.URL.Path)
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		rec, start := &recorder{ResponseWriter: w}, time.Now()
		done := false
		defer func() {
			code := rec.code
			if code == 0 {
				code = http.StatusOK
			}
			if !done { // hàm xử lý bị panic, kết nối bị cắt
				code = http.StatusInternalServerError
			}
			t.add(a, code, time.Since(start).Seconds())
		}()
		next.ServeHTTP(rec, r)
		done = true
	})
}

func (t *traffic) add(area string, code int, sec float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n == nil {
		t.n = map[string]*count{}
	}
	c := t.n[area]
	if c == nil {
		c = &count{codes: map[string]int64{}}
		t.n[area] = c
	}
	c.codes[fmt.Sprintf("%dxx", code/100)]++
	c.total++
	c.seconds += sec
	for i, le := range slow {
		if sec <= le {
			c.buckets[i]++
		}
	}
}

func (t *traffic) write(w io.Writer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	areas := slices.Sorted(maps.Keys(t.n))
	fmt.Fprint(w, "# HELP pgw_http_requests_total Yêu cầu đã trả lời, của riêng tiến trình này.\n# TYPE pgw_http_requests_total counter\n")
	for _, a := range areas {
		for _, code := range slices.Sorted(maps.Keys(t.n[a].codes)) {
			fmt.Fprintf(w, "pgw_http_requests_total{area=%q,code=%q} %d\n", a, code, t.n[a].codes[code])
		}
	}
	fmt.Fprint(w, "# HELP pgw_http_request_seconds Thời gian trả lời.\n# TYPE pgw_http_request_seconds histogram\n")
	for _, a := range areas {
		c := t.n[a]
		for i, le := range slow {
			fmt.Fprintf(w, "pgw_http_request_seconds_bucket{area=%q,le=\"%g\"} %d\n", a, le, c.buckets[i])
		}
		fmt.Fprintf(w, "pgw_http_request_seconds_bucket{area=%q,le=\"+Inf\"} %d\npgw_http_request_seconds_sum{area=%[1]q} %[3]g\npgw_http_request_seconds_count{area=%[1]q} %[2]d\n", a, c.total, c.seconds)
	}
}

// metrics chỉ mở khi có METRICS_TOKEN: con số giao dịch là chuyện kinh doanh.
func metrics(token string, t *traffic, read func(context.Context, io.Writer) error, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "cần token", http.StatusUnauthorized)
			return
		}
		var b bytes.Buffer
		up := 1
		if err := read(r.Context(), &b); err != nil { // vẫn trả phần của tiến trình, để người theo dõi biết là mất database
			log.Error("đọc số liệu lỗi", "err", err)
			b.Reset()
			up = 0
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintf(w, "# HELP pgw_database_up Đọc được database hay không.\n# TYPE pgw_database_up gauge\npgw_database_up %d\n", up)
		t.write(w)
		w.Write(b.Bytes())
	}
}
