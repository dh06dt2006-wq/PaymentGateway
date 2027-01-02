package payment

import (
	"testing"
	"time"
)

func TestPlanUntil(t *testing.T) {
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, vnTime)
	day := func(n int) *time.Time { v := now.AddDate(0, 0, n); return &v }
	for _, c := range []struct {
		name            string
		until           *time.Time
		same, currency  bool
		oldPrice, price int64
		want            time.Time
	}{
		{"mua lần đầu", nil, false, true, 0, 100, now.AddDate(0, 1, 0)},
		{"gia hạn sớm", day(10), true, true, 100, 100, now.AddDate(0, 0, 10).AddDate(0, 1, 0)},
		{"trả muộn 3 ngày thì nối tiếp hạn cũ", day(-3), true, true, 100, 100, now.AddDate(0, 0, -3).AddDate(0, 1, 0)},
		{"quá thời gian chờ thì tính từ hôm nay", day(-8), true, true, 100, 100, now.AddDate(0, 1, 0)},
		{"lên gói đắt gấp đôi: 10 ngày còn 5", day(10), false, true, 100, 200, now.AddDate(0, 0, 5).AddDate(0, 1, 0)},
		{"xuống gói rẻ bằng nửa: 10 ngày thành 20", day(10), false, true, 200, 100, now.AddDate(0, 0, 20).AddDate(0, 1, 0)},
		{"gói được cho không thì không quy đổi", day(10), false, true, 0, 100, now.AddDate(0, 1, 0)},
		{"khác loại tiền thì không quy đổi", day(10), false, false, 100, 100, now.AddDate(0, 1, 0)},
		{"gói cũ đã hết hạn", day(-2), false, true, 100, 100, now.AddDate(0, 1, 0)},
	} {
		if got := planUntil(now, c.until, c.same, c.currency, c.oldPrice, c.price, 1); !got.Equal(c.want) {
			t.Errorf("%s: %s, muốn %s", c.name, got, c.want)
		}
	}
}
