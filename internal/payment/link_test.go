package payment

import "testing"

func TestParseMoney(t *testing.T) {
	for _, c := range []struct {
		text, currency string
		want           int64
	}{
		{"100000", "VND", 100_000}, {"100.000", "VND", 100_000}, {" 1,250,000 ", "VND", 1_250_000}, {"100 000", "VND", 100_000},
		{"12", "USD", 1200}, {"12.5", "USD", 1250}, {"12,05", "USD", 1205},
		{"100.00", "VND", 0}, {"1.5", "VND", 0}, {"0", "VND", 0}, {"-5", "VND", 0}, {"1e6", "VND", 0}, {"", "VND", 0}, {"1.000", "USD", 0}, {"1.", "USD", 0}, {"9999999999999999", "VND", 0},
	} {
		got, err := ParseMoney(c.text, c.currency)
		if got != c.want || (err == nil) != (c.want > 0) {
			t.Errorf("%q %s: %d %v", c.text, c.currency, got, err)
		}
	}
}
