package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	appconfig "github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/web"
)

// P8 "xong khi", đi trọn đường chỉ bằng những gì người lạ bấm và website của họ gọi: đăng ký, thêm cổng, nối website,
// khách trả, website nhận tin có chữ ký rồi hỏi lại. Không bước nào do người vận hành hay lệnh máy chủ làm.
func TestStrangerFirstPayment(t *testing.T) {
	e := central(t, 5)
	public := httptest.NewServer(web.Handler(e.svc, slog.New(slog.DiscardHandler), web.Options{Limits: appconfig.Limits{PerIP: 300, PerKey: 300, PerMerchant: 300}, Public: true}))
	defer public.Close()
	var keys payment.Connected
	var got []string
	site := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		at, _ := strconv.ParseInt(strings.TrimPrefix(strings.Split(r.Header.Get("X-Signature"), ",")[0], "t="), 10, 64)
		if r.Header.Get("X-Signature") != notify.Sign(time.Unix(at, 0), string(b), keys.WebhookSecret) {
			t.Error("website phải kiểm tra được chữ ký")
		}
		var in struct {
			Type string
			Data struct{ ID string }
		}
		json.Unmarshal(b, &in)
		got = append(got, in.Type+" "+in.Data.ID)
	}))
	defer site.Close()

	b := e.openShop("hoa@example.com", "Hoa Tươi")
	_, body := b.get("/admin/")
	shop := regexp.MustCompile(`/admin/m/(hoa-tuoi-[a-z0-9]{6})/`).FindStringSubmatch(body)[1]
	if code, body := b.post("/admin/m/"+shop+"/channels/new?provider=mock", "code", "main", "name", "Ví điện tử", "currency", "VND", "min", "1", "max", "99000000", "cfg_secret", hookSecret); code != 200 {
		t.Fatal(code, body)
	}

	// Nút Kết nối trên website.
	res, body := b.consent(connectQuery("site", site.URL, "webhook_url", site.URL+"/hook", "return_url", site.URL+"/back"), "merchant", shop, "mine", "1")
	back, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 303 || !strings.HasPrefix(back.String(), site.URL) {
		t.Fatal(res.StatusCode, body)
	}
	in, _ := json.Marshal(map[string]string{"code": back.Query().Get("code"), "verifier": "bi-mat-cua-website"})
	res, err := http.Post(public.URL+"/connect/token", "application/json", bytes.NewReader(in))
	code, body := b.read(res, err)
	if json.Unmarshal([]byte(body), &keys); code != 200 || !strings.HasPrefix(keys.APIKey, "pgs_") {
		t.Fatal(code, "không nhận được key")
	}
	api := func(method, path, body string) (int, payment.PaymentView) {
		t.Helper()
		req, _ := http.NewRequest(method, public.URL+path, strings.NewReader(body))
		at, nonce := strconv.FormatInt(time.Now().Unix(), 10), rand.Text()
		for k, v := range map[string]string{"X-Key-Id": strings.Split(keys.APIKey, "_")[1], "X-Timestamp": at, "X-Nonce": nonce, "X-Signature": payment.SignRequest(keys.APIKey, at, nonce, method, path, []byte(body))} {
			req.Header.Set(k, v)
		}
		code, out := b.read(http.DefaultClient.Do(req))
		var p payment.PaymentView
		if json.Unmarshal([]byte(out), &p); code >= 300 {
			t.Error(method, path, code, out)
		}
		return code, p
	}

	// Khách đặt hàng rồi trả. Trang thanh toán cảnh báo cửa hàng chưa được xác minh.
	_, p := api("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"don-1","amount":250000,"currency":"VND","return_url":"%s/xong"}`, site.URL))
	checkout := public.URL + strings.TrimPrefix(p.CheckoutURL, "http://x")
	if code, body := b.read(http.Get(checkout)); code != 200 || !strings.Contains(body, "250.000 VND") || !strings.Contains(body, "chưa được xác minh") {
		t.Fatal(code, body)
	}
	stay := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err = stay.PostForm(checkout, url.Values{"channel": {"main"}})
	if code, body := b.read(res, err); code != 303 || res.Header.Get("Location") == "" {
		t.Fatal(code, body)
	}
	var ref, channel string
	e.must(e.db.QueryRow(e.ctx, `SELECT t.ref, c.uid FROM transactions t JOIN channels c ON c.id=t.channel_id JOIN payments p ON p.id=t.payment_id WHERE p.uid=$1`, p.ID).Scan(&ref, &channel))
	raw, head := mock.Sign(hookSecret, ref, gateway.StatusPaid, 250_000, "VND")
	hook, _ := http.NewRequest("POST", public.URL+"/webhooks/"+channel, bytes.NewReader(raw))
	hook.Header = head
	if code, body := b.read(http.DefaultClient.Do(hook)); code >= 300 {
		t.Fatal(code, body)
	}

	// Website nhận tin rồi hỏi lại.
	if _, err := e.hook.Deliver(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "payment.paid "+p.ID {
		t.Fatal("website chưa nhận được tin", got)
	}
	if _, p := api("GET", "/api/v1/payments/"+p.ID, ""); p.Status != "paid" || p.PaidAmount == nil || *p.PaidAmount != 250_000 {
		t.Error(p)
	}
	if _, body := b.get("/admin/m/" + shop + "/payments"); !strings.Contains(body, "don-1") || !strings.Contains(body, "Thành công") {
		t.Error("chủ cửa hàng phải thấy khoản đầu tiên", body)
	}
}
