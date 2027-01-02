package web

import (
	"errors"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Kênh hỏng xuống cuối và có ghi chú, không bao giờ bị ẩn; mở được một lần là về chỗ cũ.
func TestTroubledChannel(t *testing.T) {
	m := bridge(t)
	look := func(want ...string) {
		t.Helper()
		_, body, _ := m.page("/pay/" + m.order("xem", 50_000, "")["id"].(string))
		var got []string
		for _, b := range strings.Split(body, `<button name="channel" value="`)[1:] {
			code, rest, _ := strings.Cut(b, `"`)
			if strings.Contains(strings.SplitN(rest, "</button>", 2)[0], "Đang gặp sự cố") {
				code += " hỏng"
			}
			got = append(got, code)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("thứ tự %q, muốn %q", got, want)
		}
		m.exec(`DELETE FROM transactions WHERE payment_id IN (SELECT id FROM payments WHERE request_id LIKE 'xem%')`)
		m.exec(`DELETE FROM payments WHERE request_id LIKE 'xem%'`)
	}
	fail := func(req string) {
		t.Helper()
		if code, _ := m.choose(m.order(req, 50_000, "")["id"].(string), "alt"); code != 502 {
			t.Fatal("phải báo lỗi", code)
		}
	}
	look("alt", "main")
	m.mock.FailCreate(hookSecret+"a", &gateway.Rejection{Code: "13", Message: "sai khoá"})
	fail("f1")
	fail("f2")
	look("alt", "main") // hai lần có thể chỉ là tình cờ
	m.mock.FailCreate(hookSecret+"a", errors.New("hết giờ"))
	fail("f3")
	look("main", "alt hỏng")
	m.mock.FailCreate(hookSecret+"a", nil) // khách vẫn chọn được kênh bị xếp cuối
	m.attempt(m.order("lai", 50_000, "")["id"].(string), "alt")
	look("alt", "main")

	m.exec(`UPDATE transactions SET created_at=now()-interval '2 hours'`) // chuyện cũ không tính
	look("alt", "main")
	m.exec(`INSERT INTO incidents (kind, subject, detail) VALUES ('provider','mock','x')`)
	look("alt hỏng", "main hỏng") // cả cổng đều hỏng: giữ thứ tự, vẫn cho chọn
	m.exec(`UPDATE incidents SET seen_at=now()-interval '11 minutes'`)
	look("alt", "main") // bộ giám sát đã dừng thì không tin kết quả cũ
	m.exec(`UPDATE incidents SET seen_at=now(), ended_at=now()`)
	look("alt", "main")
	m.exec(`ALTER TABLE incidents RENAME TO x`) // không xét được thì trang vẫn mở
	look("alt", "main")
}
