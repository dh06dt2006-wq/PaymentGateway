package web

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// shopSite là một website giả: tự giữ verifier, đổi mã lấy key và nhận webhook như plugin thật.
type shopSite struct {
	*merchant
	srv      *httptest.Server
	verifier string
	keys     payment.Connected
	mu       sync.Mutex
	got      []string
	bad      int
}

func (m *merchant) owner() audit.Actor {
	m.Helper()
	by := audit.Actor{Name: "chu@example.com"}
	m.scan(&by.UserID, `WITH u AS (INSERT INTO admin_users (email, password_hash) VALUES ('chu@example.com','x') ON CONFLICT (email) DO UPDATE SET email=excluded.email RETURNING id),
		mu AS (INSERT INTO merchant_users (merchant_id, user_id, role) SELECT `+strconv.FormatInt(m.id, 10)+`, id, 'admin' FROM u ON CONFLICT DO NOTHING) SELECT id FROM u`)
	return by
}

func (m *merchant) site() *shopSite {
	s := &shopSite{merchant: m}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		ts, _ := strconv.ParseInt(strings.TrimPrefix(strings.Split(r.Header.Get("X-Signature"), ",")[0], "t="), 10, 64)
		if r.Header.Get("X-Signature") != notify.Sign(time.Unix(ts, 0), string(b), s.keys.WebhookSecret) {
			s.bad++
		}
		var e struct {
			Type string
			Data payment.PaymentView
		}
		json.Unmarshal(b, &e)
		s.got = append(s.got, e.Type+" "+e.Data.RequestID)
	}))
	m.Cleanup(s.srv.Close)
	return s
}

func (s *shopSite) request() payment.ConnectRequest {
	s.verifier = rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(s.verifier))
	return payment.ConnectRequest{Site: s.srv.URL, Platform: "thử", WebhookURL: s.srv.URL + "/hook", ReturnURL: s.srv.URL + "/back?x=1",
		State: rand.Text(), Challenge: base64.RawURLEncoding.EncodeToString(h[:]), Scopes: payment.ConnectScopes}
}

func (s *shopSite) approve() string {
	s.Helper()
	code, err := s.svc.ApproveConnection(store.Merchant(s.Context(), s.id), s.owner(), s.id, s.request(), map[string]int64{"VND": 50_000})
	if err != nil {
		s.Fatal(err)
	}
	return code
}

func (s *shopSite) exchange(code, verifier string) (int, payment.Connected) {
	s.Helper()
	b, _ := json.Marshal(map[string]string{"code": code, "verifier": verifier})
	res, err := http.Post(s.url+"/connect/token", "application/json", bytes.NewReader(b))
	if err != nil {
		s.Fatal(err)
	}
	defer res.Body.Close()
	var out payment.Connected
	json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (s *shopSite) connect() *shopSite {
	s.Helper()
	code := s.approve()
	st, out := s.exchange(code, s.verifier)
	if st != 200 || !strings.HasPrefix(out.APIKey, "pgs_") || !strings.HasPrefix(out.WebhookSecret, "whsec_") {
		s.Fatal(st, out)
	}
	s.keys = out
	return s
}

// api gọi bằng key vừa được cấp, có ký.
func (s *shopSite) api(method, path, body string) (int, string) {
	s.Helper()
	res, err := http.DefaultClient.Do(s.signed(s.keys.APIKey, method, path, body, time.Now()))
	if err != nil {
		s.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func (s *shopSite) newOrder(req string) string {
	s.Helper()
	code, out := s.api("POST", "/api/v1/payments", `{"request_id":"`+req+`","amount":20000,"currency":"VND","description":"`+mark+`","return_url":"`+s.srv.URL+`/xong"}`)
	if code != 201 {
		s.Fatal(code, out)
	}
	return regexp.MustCompile(`pay_\w+`).FindString(out)
}

func (s *shopSite) events(hooks *notify.Service) string {
	s.Helper()
	for {
		n, err := hooks.Deliver(s.Context())
		if err != nil {
			s.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bad > 0 {
		s.Error("webhook ký bằng khoá không phải của website này")
	}
	out := strings.Join(s.got, ", ")
	s.got = nil
	return out
}

func (m *merchant) hooks() *notify.Service {
	k, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		m.Fatal(err)
	}
	return notify.New(m.db, secret.LocalBox(k), true, slog.New(slog.DiscardHandler))
}

func TestConnectCode(t *testing.T) {
	m := bridge(t)
	s := m.site()

	// Mã bị lộ mà không có verifier thì vô dụng, và thử một lần là mất.
	code := s.approve()
	if st, out := s.exchange(code, "doan-bua"); st != 401 || out.APIKey != "" {
		t.Error("đổi được mã khi không có verifier", st)
	}
	if st, _ := s.exchange(code, s.verifier); st != 401 {
		t.Error("mã đã bị thử sai vẫn dùng được", st)
	}
	code = s.approve()
	m.exec(`UPDATE connect_codes SET expires_at=now()-interval '1 second'`)
	if st, _ := s.exchange(code, s.verifier); st != 401 {
		t.Error("mã hết hạn vẫn dùng được", st)
	}
	code = s.approve()
	m.exec(`UPDATE merchant_users SET role='viewer'`)
	if st, _ := s.exchange(code, s.verifier); st != 401 {
		t.Error("người đồng ý đã mất quyền mà vẫn kết nối được", st)
	}
	m.exec(`UPDATE merchant_users SET role='admin'`)
	code = s.approve()
	m.exec(`UPDATE merchants SET enabled=false`)
	if st, _ := s.exchange(code, s.verifier); st != 401 {
		t.Error("merchant bị khoá vẫn kết nối được", st)
	}
	m.exec(`UPDATE merchants SET enabled=true`)

	code = s.approve()
	var hash []byte
	m.scan(&hash, `SELECT code_hash FROM connect_codes`)
	if bytes.Contains(hash, []byte(code)) {
		t.Error("mã phải lưu dạng băm")
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if st, _ := s.exchange(code, s.verifier); st == 200 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	var keys int
	m.scan(&keys, `SELECT count(*) FROM api_keys WHERE connection_id IS NOT NULL AND revoked_at IS NULL`)
	if ok.Load() != 1 || keys != 1 {
		t.Error("một mã đổi được nhiều key", ok.Load(), keys)
	}

	res, err := noFollow.Get(m.url + "/connect?site=" + url.QueryEscape("https://a.example") + "&x=1")
	if err != nil || res.StatusCode != 303 || !strings.HasPrefix(res.Header.Get("Location"), "/admin/connect?site=https%3A%2F%2Fa.example") {
		t.Error(err, res.StatusCode, res.Header)
	}
}

// Hai website chung một merchant: mỗi bên chỉ thấy đơn và nhận tin của mình.
func TestConnectionsApart(t *testing.T) {
	m := bridge(t)
	hooks := m.hooks()
	m.exec(`UPDATE merchants SET webhook_url=''`)
	a, b := m.site().connect(), m.site().connect()

	pay := a.newOrder("p1")
	m.pay(m.attempt(pay, "main"), gateway.StatusPaid, 20_000)
	if got := a.events(hooks); got != "payment.paid p1" {
		t.Error(got)
	}
	if got := b.events(hooks); got != "" {
		t.Error("website b nhận tin của a", got)
	}

	// Quét MỌI đường dẫn bằng key của b, với mã thật của a.
	before := testdb.Snapshot(t, m.db, m.id)
	delete(before, "api_nonces")
	delete(before, "api_keys") // giờ dùng gần nhất
	for _, route := range (&server{}).api() {
		method, path, _ := strings.Cut(route.pattern, " ")
		if path == "/api/v1/connection" {
			continue
		}
		body := map[string]string{"/api/v1/payments": `{"request_id":"p1","amount":20000,"currency":"VND","description":"` + mark + `","return_url":"` + a.srv.URL + `/xong"}`,
			"/api/v1/payments/{id}/refunds": `{"request_id":"f1","amount":1000}`, "/api/v1/credit_quotes": `{"amount":5000,"currency":"VND"}`}[path]
		full := strings.NewReplacer("{id}", pay, "{action}", "cancel", "{account}", "u", "{ref}", "x").Replace(path)
		code, out := b.api(method, full, body)
		if strings.Contains(out, mark) || strings.Contains(out, pay) || code >= 500 {
			t.Errorf("%s: %d %s", route.pattern, code, out)
		}
		if strings.Contains(path, "/payments/{id}") && code != 404 || method == "POST" && code < 400 {
			t.Errorf("%s: key của b chạm được đơn của a: %d %s", route.pattern, code, out)
		}
		if strings.Contains(path, "card") || strings.Contains(path, "autopay") || strings.Contains(path, "wallet") || strings.Contains(path, "topup") || strings.Contains(path, "transactions") {
			if code != 403 {
				t.Errorf("%s: website không được dùng: %d", route.pattern, code)
			}
		}
	}
	after := testdb.Snapshot(t, m.db, m.id)
	delete(after, "api_nonces")
	delete(after, "api_keys")
	if !maps.Equal(before, after) {
		t.Error("key của b đã sửa dữ liệu", before, after)
	}

	// Hoàn tiền: đúng hạn mức đã đồng ý, kết quả báo về đúng website.
	if code, out := a.api("POST", "/api/v1/payments/"+pay+"/refunds", `{"request_id":"f1","amount":5000}`); code != 201 {
		t.Error(code, out)
	}
	if got := a.events(hooks); !strings.HasPrefix(got, "refund.succeeded") {
		t.Error(got)
	}

	// Ngắt a: key chết ngay, tin đang chờ không gửi nữa; b không bị ảnh hưởng.
	late := a.newOrder("p2")
	m.pay(m.attempt(late, "main"), gateway.StatusPaid, 20_000)
	if code, out := a.api("DELETE", "/api/v1/connection", ""); code != 200 {
		t.Fatal(code, out)
	}
	if code, _ := a.api("GET", "/api/v1/payments/"+pay, ""); code != 401 {
		t.Error("đã ngắt mà key còn dùng được", code)
	}
	if got := a.events(hooks); got != "" {
		t.Error("đã ngắt mà vẫn gửi", got)
	}
	if code, _ := b.api("GET", "/api/v1/channels", ""); code != 200 {
		t.Error("ngắt a làm hỏng b", code)
	}
	if code, _ := m.call("DELETE", "/api/v1/connection", ""); code != 404 {
		t.Error("key tạo tay không phải kết nối", code)
	}

	// Kết nối lại: key mới, vẫn thấy đơn cũ của mình.
	old := a.keys.APIKey
	a.connect()
	if code, out := a.api("GET", "/api/v1/payments/"+late, ""); code != 200 || !strings.Contains(out, `"paid"`) {
		t.Error(code, out)
	}
	a.keys.APIKey, old = old, a.keys.APIKey
	if code, _ := a.api("GET", "/api/v1/channels", ""); code != 401 {
		t.Error("kết nối lại mà key cũ còn dùng được", code)
	}
	a.keys.APIKey = old
	var events int
	m.scan(&events, `SELECT count(*) FROM audit_logs WHERE action LIKE 'connection.%'`)
	if events != 7 { // 3 lần đồng ý, 3 lần kết nối, 1 lần ngắt
		t.Error("nhật ký thiếu", events)
	}
}

// Website đang dùng key tạo tay rồi chuyển sang nút Kết nối khi khách còn trả dở.
func TestConnectAdoptsPayments(t *testing.T) {
	m := bridge(t)
	s := m.site()
	if err := m.svc.SetReturnOrigins(store.System(t.Context()), audit.CLI, m.id, []string{s.srv.URL, "https://khac.example"}); err != nil {
		t.Fatal(err)
	}
	mine := m.order("cu", 10_000, `,"return_url":"`+s.srv.URL+`/xong"`)["id"].(string)
	other := m.order("khac", 10_000, `,"return_url":"https://khac.example/xong"`)["id"].(string)
	s.connect()
	if code, _ := s.api("GET", "/api/v1/payments/"+other, ""); code != 404 {
		t.Error("nhận nhầm đơn của website khác", code)
	}
	m.pay(m.attempt(mine, "main"), gateway.StatusPaid, 10_000)
	m.pay(m.attempt(other, "main"), gateway.StatusPaid, 10_000)
	m.exec(`UPDATE merchants SET webhook_url=''`)
	if got := s.events(m.hooks()); got != "payment.paid cu" {
		t.Error(got)
	}
	var list int
	if ks, err := m.svc.ListAPIKeys(store.Merchant(t.Context(), m.id), m.id); err != nil || len(ks) != 1 {
		t.Error("key của website không hiện ở trang API key", len(ks), err)
	}
	m.scan(&list, `SELECT cardinality(return_origins) FROM merchants`)
	if list != 2 {
		t.Error("tên miền bị khai hai lần", list)
	}
}

func TestConnectRequestRules(t *testing.T) {
	good := payment.ConnectRequest{Site: "https://Shop.example/cua-hang/", WebhookURL: "https://shop.example/?wc-api=x", ReturnURL: "https://shop.example/wp-admin/admin-post.php?action=x",
		State: "0123456789abcdef", Challenge: strings.Repeat("a", 43), Scopes: []string{payment.ScopeRefund}}
	r := good
	if err := r.Validate(); err != nil || r.Site != "https://shop.example/cua-hang" || r.Origin() != "https://shop.example" || len(r.Scopes) != 3 {
		t.Fatal(err, r)
	}
	if got := r.Return("code", "a&b"); got != "https://shop.example/wp-admin/admin-post.php?action=x&code=a%26b&state=0123456789abcdef" {
		t.Error(got)
	}
	for name, bad := range map[string]func(r *payment.ConnectRequest){
		"http":               func(r *payment.ConnectRequest) { r.Site = "http://shop.example" },
		"quay về nơi khác":   func(r *payment.ConnectRequest) { r.ReturnURL = "https://ke-gian.example/" },
		"tên miền con":       func(r *payment.ConnectRequest) { r.ReturnURL = "https://a.shop.example/" },
		"cổng khác":          func(r *payment.ConnectRequest) { r.ReturnURL = "https://shop.example:8443/" },
		"tài khoản trên URL": func(r *payment.ConnectRequest) { r.ReturnURL = "https://shop.example@ke-gian.example/" },
		"javascript":         func(r *payment.ConnectRequest) { r.ReturnURL = "javascript:alert(1)" },
		"không có scheme":    func(r *payment.ConnectRequest) { r.ReturnURL = "//shop.example/" },
		"webhook nơi khác":   func(r *payment.ConnectRequest) { r.WebhookURL = "https://ke-gian.example/" },
		"dấu cách CSP":       func(r *payment.ConnectRequest) { r.Site = "https://shop.example; script-src *" },
		"xin trừ thẻ":        func(r *payment.ConnectRequest) { r.Scopes = []string{payment.ScopeCharge} },
		"thiếu challenge":    func(r *payment.ConnectRequest) { r.Challenge = "" },
		"thiếu state":        func(r *payment.ConnectRequest) { r.State = "" },
		"query trong site":   func(r *payment.ConnectRequest) { r.Site = "https://shop.example/?a=1" },
	} {
		r := good
		if bad(&r); r.Validate() == nil {
			t.Error("phải từ chối", name)
		}
	}
}
