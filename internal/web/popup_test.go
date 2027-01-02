package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

func popupShop(t *testing.T) *merchant {
	m := bridge(t)
	if err := m.svc.SetEmbed(store.System(context.Background()), audit.CLI, m.id, true); err != nil {
		t.Fatal(err)
	}
	return m
}

// Cửa sổ bật lên: trang của cổng mở ở tab khác, khung đứng chờ, và tab kia không mở trang của merchant thêm lần nữa.
func TestPopup(t *testing.T) {
	m := popupShop(t)
	id := m.order("p1", 5000, `,"return_url":"https://shop.example/xong"`)["id"].(string)
	page := "/pay/" + id + "?embed=popup"
	_, body, h := m.page(page)
	if !strings.Contains(body, `action="`+page+`" target="_blank" rel="noopener"`) || !strings.Contains(body, `target="_top">Quay về`) || h.Get("Refresh") != "" {
		t.Error("khung khi chưa chọn cổng", body, h)
	}
	res, err := noFollow.PostForm(m.url+page, url.Values{"channel": {"main"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	c := res.Cookies()
	if len(c) != 1 || c[0].Value != id || !c[0].HttpOnly || c[0].Path != "/return/" || c[0].Secure { // máy thử chạy http
		t.Fatal(res.StatusCode, c)
	}
	ref := res.Header.Get("Location")[strings.LastIndex(res.Header.Get("Location"), "/")+1:]
	_, body, h = m.page(page)
	if h.Get("Refresh") != "6; url=/return/"+ref+"?embed=popup" || !strings.Contains(body, "ở tab vừa mở") {
		t.Error("khung phải tự chờ", h.Get("Refresh"), body)
	}
	back := func(path string, cookies ...*http.Cookie) string {
		q, _ := http.NewRequest("GET", m.url+path, nil)
		for _, c := range cookies {
			q.AddCookie(c)
		}
		res, err := noFollow.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.Header.Get("Location")
	}
	if got := back("/return/" + ref + "?embed=popup"); got != page {
		t.Error("khung hỏi lại khi chưa có kết quả", got)
	}
	m.pay(ref, "paid", 5000)
	if got := back("/return/" + ref + "?embed=popup"); got != page {
		t.Error("khung không được chuyển sang trang của merchant", got)
	}
	if got := back("/return/"+ref, c[0]); got != "/pay/"+id {
		t.Error("tab của cổng phải mời khách đóng", got)
	}
	for _, other := range [][]*http.Cookie{nil, {{Name: popupCookie, Value: "pay_khac"}}} {
		if got := back("/return/"+ref, other...); !strings.HasPrefix(got, "https://shop.example/xong?") {
			t.Error("cách thường vẫn về trang của merchant", got)
		}
	}
	if _, body, h = m.page(page); !strings.Contains(body, "Đã thanh toán") || h.Get("Refresh") != "" {
		t.Error("khung phải hiện kết quả", body)
	}
}

func TestPopupScript(t *testing.T) {
	m := bridge(t)
	res, err := http.Get(m.url + "/pay/checkout.js")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") || res.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error(res.StatusCode, res.Header)
	}
	// Chạy trong trang của người khác: không gửi, không đọc, không nghe gì.
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "postMessage", "innerHTML", "cookie", "localStorage", "eval(", "'message'"} {
		if strings.Contains(string(body), bad) {
			t.Error("script không được dùng", bad)
		}
	}
}

// TestPopupBrowser mua hàng thật trong Chromium. Chạy bằng scripts/test-browser.sh.
func TestPopupBrowser(t *testing.T) {
	script := os.Getenv("POPUP_TEST")
	if script == "" {
		t.Skip("cần scripts/test-browser.sh")
	}
	m := popupShop(t)
	var urls []string
	for _, req := range []string{"b1", "b2"} {
		urls = append(urls, m.order(req, 5000, `,"return_url":"https://shop.example/xong"`)["checkout_url"].(string))
	}
	cmd := exec.Command("node", append([]string{script}, urls...)...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}
