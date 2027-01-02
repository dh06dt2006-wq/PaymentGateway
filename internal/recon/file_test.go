package recon

import (
	"slices"
	"strings"
	"testing"
)

func TestParseAmount(t *testing.T) {
	for _, c := range []struct {
		in, cur string
		want    int64 // -1: phải báo lỗi
	}{
		{"100000", "VND", 100000}, {"100.000", "VND", 100000}, {"100,000 đ", "VND", 100000}, {"1.234.567 VND", "VND", 1234567},
		{"1,234,567.00", "VND", 1234567}, {"1.234.567,00", "VND", 1234567}, {"100000.0", "VND", 100000}, {"100.00", "VND", 100},
		{"100,5", "VND", -1}, {"1.23.456", "VND", -1}, {"1.234,567", "VND", -1}, {"-5000", "VND", -1}, {"1E+05", "VND", -1}, {"", "VND", -1},
		{"99999999999999999999", "VND", -1}, {"12.34", "USD", 1234}, {"12,3", "USD", 1230}, {"$1,234.56", "USD", 123456}, {"1.234,56", "USD", 123456}, {"5", "USD", 500},
	} {
		got, err := parseAmount(c.in, c.cur)
		if err != nil {
			got = -1
		}
		if got != c.want {
			t.Errorf("%q %s: %d, muốn %d", c.in, c.cur, got, c.want)
		}
	}
}

func TestParseCSV(t *testing.T) {
	// Có BOM, dòng tựa đề, dấu chấm phẩy, tiêu đề tiếng Việt dạng tổ hợp dấu rời.
	in := "\ufeffBÁO CÁO GIAO DỊCH\n\nSTT;Mã đơn hàng;Mã giao dịch;Số tiền;Trạng thái\n1;261225_261225000000001;T1;100.000;THÀNH CÔNG\n2;'261225000000002;T2;5.000;Lỗi\n"
	tb, m, err := ParseCSV([]byte(strings.ReplaceAll(in, "ố", "o\u0302\u0301")))
	if err != nil || m.Ref != 1 || m.ProviderRef != 2 || m.Amount != 3 || m.Status != 4 || !slices.Equal(tb.Lines, []int{4, 5}) {
		t.Fatal(tb, m, err)
	}
	rs := tb.rows(m, "VND")
	if rs[0].ref != "261225000000001" || !rs[0].paid || rs[0].amount != 100000 || rs[1].ref != "261225000000002" || rs[1].paid {
		t.Fatalf("%+v", rs)
	}
	for _, bad := range []string{"", "chỉ một cột\na\n", "ref,amount\n", "ref,amount\n\"a,1\nb,2\n", "ref,amount\n\xff\xfe,1\n"} {
		if _, _, err := ParseCSV([]byte(bad)); err == nil {
			t.Errorf("chấp nhận %q", bad)
		}
	}
}
