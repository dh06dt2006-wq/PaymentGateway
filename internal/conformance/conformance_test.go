package conformance

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// app là ứng dụng tích hợp mẫu. bug bật một lỗi hay gặp để chứng minh bộ kiểm thử bắt được.
type app struct {
	bug, core string
	mu        sync.Mutex
	orders    map[string]*appOrder
}

type appOrder struct {
	order
	requestID string
	times     int
}

func (a *app) call(method, path string, body []byte) (p payment.PaymentView, err error) {
	req, _ := http.NewRequest(method, a.core+path, bytes.NewReader(body))
	ts, nonce := strconv.FormatInt(time.Now().Unix(), 10), rand.Text()
	if a.bug == "nonce cố định" {
		nonce = strings.Repeat("a", 20)
	}
	req.Header.Set("X-Key-Id", KeyID)
	req.Header.Set("X-Timestamp", ts)
	req.Header.Set("X-Nonce", nonce)
	req.Header.Set("X-Signature", payment.SignRequest(APIKey, ts, nonce, method, path, body))
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return p, err
	}
	defer res.Body.Close()
	if !ok(res.StatusCode) {
		return p, io.EOF
	}
	return p, json.NewDecoder(res.Body).Decode(&p)
}

func (a *app) verify(header string, body []byte) bool {
	parts := strings.Split(header, ",")
	ts, err := strconv.ParseInt(strings.TrimPrefix(parts[0], "t="), 10, 64)
	if a.bug == "không kiểm tra chữ ký" {
		return true
	}
	if err != nil || (time.Since(time.Unix(ts, 0)).Abs() > 5*time.Minute && a.bug != "không kiểm tra giờ") {
		return false
	}
	if a.bug == "chỉ đọc chữ ký đầu" {
		parts = parts[:2]
	}
	_, want, _ := strings.Cut(notify.Sign(time.Unix(ts, 0), string(body), WebhookSecret), ",")
	return slices.ContainsFunc(parts[1:], func(p string) bool { return hmac.Equal([]byte(p), []byte(want)) })
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == "POST" && r.URL.Path == "/orders":
		var o order
		json.Unmarshal(body, &o)
		a.mu.Lock()
		rec := a.orders[o.ID]
		if rec == nil {
			rec = &appOrder{order: o, requestID: "don-" + o.ID}
			a.orders[o.ID] = rec
		}
		if a.bug == "request_id mới mỗi lần" {
			rec.requestID = rand.Text()
		}
		req := map[string]any{"request_id": rec.requestID, "amount": o.Amount, "currency": o.Currency}
		if a.bug == "sai đơn vị tiền" && o.Currency == "USD" {
			req["amount"] = o.Amount / 100
		}
		a.mu.Unlock()
		b, _ := json.Marshal(req)
		p, err := a.call("POST", "/api/v1/payments", b)
		if a.bug == "tạo hai thanh toán" {
			a.call("POST", "/api/v1/payments", bytes.Replace(b, []byte("don-"), []byte("x-"), 1))
		}
		if a.bug == "đổi checkout_url" {
			p.CheckoutURL += "?utm=1"
		}
		if a.bug == "giao khi core lỗi" && err != nil {
			a.mu.Lock()
			rec.times++
			a.mu.Unlock()
		}
		if err != nil {
			w.WriteHeader(502)
			return
		}
		reply(w, 200, map[string]string{"checkout_url": p.CheckoutURL})
	case r.Method == "GET":
		a.mu.Lock()
		defer a.mu.Unlock()
		o := a.orders[strings.TrimPrefix(r.URL.Path, "/orders/")]
		if o == nil || a.bug == "không xem được đơn" {
			w.WriteHeader(404)
			return
		}
		reply(w, 200, orderState{o.times > 0, o.times})
	case r.URL.Path == "/hook":
		w.WriteHeader(a.hook(r.Header.Get("X-Signature"), body))
	}
}

func (a *app) hook(sig string, body []byte) int {
	if !a.verify(sig, body) {
		return 401
	}
	var m struct {
		Type string
		Data payment.PaymentView
	}
	if json.Unmarshal(body, &m) != nil {
		return 400
	}
	switch m.Type {
	case "payment.paid":
	case "payment.review":
		if a.bug != "giao cả khi chờ duyệt" {
			return 200
		}
	case "payment.expired":
		if a.bug == "tin hết hạn huỷ đơn đã trả" {
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, o := range a.orders {
				if o.requestID == m.Data.RequestID {
					o.times = 0
				}
			}
		}
		return 200
	default:
		if a.bug == "báo lỗi với loại lạ" {
			return 400
		}
		return 200
	}
	p := m.Data
	if a.bug != "không hỏi lại" {
		var err error
		if p, err = a.call("GET", "/api/v1/payments/"+m.Data.ID, nil); err != nil {
			return 503
		}
	}
	id := p.RequestID
	if a.bug == "tin mã đơn trong webhook" {
		id = m.Data.RequestID
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, o := range a.orders {
		if o.requestID != id {
			continue
		}
		early := a.bug == "giao cả khi chờ duyệt" && p.Status == "review"
		if p.Status != "paid" && !early || o.times > 0 && a.bug != "giao mỗi lần có tin" {
			return 200
		}
		if !early && a.bug != "không so tiền" && (p.PaidAmount == nil || *p.PaidAmount != o.Amount || p.Amount != o.Amount) ||
			a.bug != "không so tiền tệ" && p.Currency != o.Currency {
			return 200
		}
		o.times++
		return 200
	}
	return 404
}

func newKit(t *testing.T, bug string) *Kit {
	t.Helper()
	a := &app{bug: bug, orders: map[string]*appOrder{}}
	appSrv := httptest.NewServer(a)
	t.Cleanup(appSrv.Close)
	var k *Kit
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { k.ServeHTTP(w, r) }))
	t.Cleanup(core.Close)
	a.core = core.URL
	k = New(core.URL, Config{App: appSrv.URL, Webhook: appSrv.URL + "/hook", Quiet: 5 * time.Millisecond, Settle: 200 * time.Millisecond})
	return k
}

func runKit(t *testing.T, bug string) (failed []string) {
	t.Helper()
	n := newKit(t, bug).Run(context.Background(), func(r Result) {
		if r.Err != nil {
			failed = append(failed, r.Name)
			t.Logf("%s: %s: %v", bug, r.Name, r.Err)
		}
	})
	if n != len(failed) {
		t.Error(n, failed)
	}
	return failed
}

func TestGoodAppPasses(t *testing.T) {
	if f := runKit(t, ""); len(f) != 0 {
		t.Error(f)
	}
}

// Mỗi lỗi phải bị đúng tình huống dành cho nó bắt.
func TestBuggyAppsFail(t *testing.T) {
	for bug, want := range map[string]string{
		"nonce cố định":              "Trả tiền bình thường",
		"sai đơn vị tiền":            "Tiền có phần lẻ (12,34 USD)",
		"không kiểm tra chữ ký":      "Webhook sai chữ ký",
		"không kiểm tra giờ":         "Webhook cũ bị gửi lại",
		"chỉ đọc chữ ký đầu":         "Đang đổi khoá: tin có hai chữ ký",
		"giao mỗi lần có tin":        "Webhook lặp, kể cả cùng lúc",
		"không hỏi lại":              "Webhook nói đã trả nhưng core nói chưa",
		"không so tiền":              "Nhận thiếu tiền",
		"không so tiền tệ":           "Sai tiền tệ",
		"tin mã đơn trong webhook":   "Sai mã đơn",
		"giao cả khi chờ duyệt":      "Tiền về lệch, chờ người duyệt",
		"tin hết hạn huỷ đơn đã trả": "Hết hạn rồi tiền mới về",
		"request_id mới mỗi lần":     "Mất câu trả lời khi tạo thanh toán",
		"báo lỗi với loại lạ":        "Loại sự kiện lạ",
		"tạo hai thanh toán":         "Trả tiền bình thường",
		"đổi checkout_url":           "Trả tiền bình thường",
		"không xem được đơn":         "Trả tiền bình thường",
		"giao khi core lỗi":          "Core lỗi khi tạo thanh toán",
	} {
		t.Run(bug, func(t *testing.T) {
			t.Parallel()
			if f := runKit(t, bug); !slices.Contains(f, want) {
				t.Errorf("phải hỏng ở %q, đang hỏng: %v", want, f)
			}
		})
	}
}

// Bộ mẫu trong docs dùng cho mọi ngôn ngữ phải khớp với cách core ký.
func TestVectors(t *testing.T) {
	b, err := os.ReadFile("../../docs/api/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Requests []struct{ Name, Key, KeyID, Timestamp, Nonce, Method, URI, Body, Signature string }
		Webhooks []struct {
			Name, Secret, Header, Body string
			Now                        int64
			Valid                      bool
		}
	}
	if err := json.Unmarshal(b, &v); err != nil || len(v.Requests) < 3 || len(v.Webhooks) < 5 {
		t.Fatal(err, len(v.Requests), len(v.Webhooks))
	}
	for _, r := range v.Requests {
		if got := payment.SignRequest(r.Key, r.Timestamp, r.Nonce, r.Method, r.URI, []byte(r.Body)); got != r.Signature {
			t.Errorf("%s: %s", r.Name, got)
		}
		if strings.Split(r.Key, "_")[1] != r.KeyID {
			t.Error(r.Name, "key_id")
		}
	}
	for _, w := range v.Webhooks {
		parts := strings.Split(w.Header, ",")
		ts, _ := strconv.ParseInt(strings.TrimPrefix(parts[0], "t="), 10, 64)
		_, want, _ := strings.Cut(notify.Sign(time.Unix(ts, 0), w.Body, w.Secret), ",")
		if got := slices.Contains(parts[1:], want) && max(w.Now-ts, ts-w.Now) <= 300; got != w.Valid {
			t.Errorf("%s: %v (đúng ra %s)", w.Name, got, want)
		}
	}
}
