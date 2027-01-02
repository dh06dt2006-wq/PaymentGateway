package conformance

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type dying struct {
	left int
	died bool
}

func (d *dying) RoundTrip(r *http.Request) (*http.Response, error) {
	if d.left--; d.left < 0 {
		d.died = true
		return nil, errors.New("ứng dụng đã tắt")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// Ứng dụng tắt ở bất kỳ bước nào thì không tình huống nào được báo là đạt.
func TestAppDies(t *testing.T) {
	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if strings.HasPrefix(s.name, "Webhook lặp") {
				t.Skip("gửi song song nên không đếm được bước; lỗi được thử ở TestBuggyAppsFail")
			}
			for n := 0; ; n++ {
				k := newKit(t, "")
				k.cfg.Quiet = time.Millisecond
				d := &dying{left: n}
				k.client.Transport = d
				if err := s.run(k, t.Context()); (err != nil) != d.died {
					t.Errorf("bước %d: %v", n, err)
				}
				if !d.died {
					return
				}
			}
		})
	}
}

// Các tin gửi song song hỏng hết thì tin gửi lại sau đó phải bắt được.
func TestDuplicatesAgainstDeadApp(t *testing.T) {
	for _, s := range scenarios {
		if !strings.HasPrefix(s.name, "Webhook lặp") {
			continue
		}
		for _, hooks := range []int{0, 6} { // 6: năm tin song song và tin gửi lại đầu tiên đều tới
			k := newKit(t, "")
			left := hooks
			k.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/hook") {
					k.mu.Lock()
					left--
					dead := left < 0
					k.mu.Unlock()
					if dead {
						return nil, errors.New("ứng dụng đã tắt")
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			if s.run(k, t.Context()) == nil {
				t.Error(hooks)
			}
		}
		k := newKit(t, "")
		k.client.Transport = &dying{}
		if s.run(k, t.Context()) == nil {
			t.Error("không tạo được đơn")
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Core giả nói rõ ứng dụng ký sai ở đâu.
func TestFakeCoreExplains(t *testing.T) {
	k := New("http://core/", Config{App: "http://127.0.0.1:1/"})
	call := func(method, path, body string, edit func(http.Header)) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), strings.Repeat("n", 16)+strconv.Itoa(len(k.nonces))
		r.Header.Set("X-Key-Id", KeyID)
		r.Header.Set("X-Timestamp", ts)
		r.Header.Set("X-Nonce", nonce)
		r.Header.Set("X-Signature", payment.SignRequest(APIKey, ts, nonce, method, path, []byte(body)))
		if edit != nil {
			edit(r.Header)
		}
		w := httptest.NewRecorder()
		k.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	set := func(name, v string) func(http.Header) { return func(h http.Header) { h.Set(name, v) } }
	for want, edit := range map[string]func(http.Header){
		"thay vì ký": set("Authorization", "Bearer x"), "X-Key-Id phải": set("X-Key-Id", "x"), "X-Timestamp phải": set("X-Timestamp", "1"),
		"X-Nonce phải dài": set("X-Nonce", "x"), "X-Signature sai": set("X-Signature", "x"),
	} {
		if code, body := call("GET", "/api/v1/payments/x", "", edit); code != 401 || !strings.Contains(body, want) {
			t.Error(want, code, body)
		}
	}
	const path = "/api/v1/payments"
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", path + "/x", "", 404}, {"DELETE", path, "", 404}, {"POST", path, `{"la":1}`, 400}, {"POST", path, `{"request_id":"a","amount":0,"currency":"VND"}`, 400},
		{"POST", path, `{"request_id":"a","amount":5,"currency":"VND"}`, 201}, {"POST", path, `{"request_id":"a","amount":5,"currency":"VND"}`, 200},
		{"POST", path, `{"request_id":"a","amount":6,"currency":"VND"}`, 409},
	} {
		if code, body := call(c.method, c.path, c.body, nil); code != c.want {
			t.Error(c, code, body)
		}
	}

	// Địa chỉ ứng dụng sai dạng, và dừng giữa chừng.
	bad := New("http://core", Config{App: "http://\x7f", Webhook: "http://\x7f"})
	_, e1 := bad.checkout(t.Context(), order{})
	_, e2 := bad.state(t.Context(), order{})
	_, e3 := bad.send(t.Context(), "", "")
	if e1 == nil || e2 == nil || e3 == nil {
		t.Error(e1, e2, e3)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sleep(ctx, time.Hour)
	if n := bad.Run(ctx, func(Result) {}); n != 1 {
		t.Error("đã dừng mà còn chạy tiếp", n)
	}
}
