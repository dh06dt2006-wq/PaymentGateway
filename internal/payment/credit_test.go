package payment

import "testing"

func TestCreditCompute(t *testing.T) {
	c := CreditConfig{PerAmount: 1000, Credits: 10,
		Bonuses:  []CreditBonus{{1_000_000, 20}, {500_000, 10}},
		Packages: []CreditPackage{{100_000, 1500}}}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	for amount, want := range map[int64]int64{
		99: 0, 100: 1, 1999: 19, // làm tròn xuống
		100_000: 1500, 100_001: 1000, // gói chỉ áp cho đúng số tiền
		499_999: 4999, 500_000: 5500, 999_999: 10_998, 1_000_000: 12_000,
	} {
		if got, err := c.Compute(amount); err != nil || got != want {
			t.Errorf("%d: %d %v, muốn %d", amount, got, err, want)
		}
	}
	// Tích trung gian vượt int64 nhưng kết quả thì không.
	if got, err := (CreditConfig{PerAmount: maxAmount, Credits: maxAmount}).Compute(maxAmount); err != nil || got != maxAmount {
		t.Error(got, err)
	}
	if _, err := (CreditConfig{PerAmount: 1, Credits: 2}).Compute(maxAmount); err == nil {
		t.Error("credit quá lớn phải báo lỗi")
	}
	if got, _ := (CreditConfig{Packages: c.Packages}).Compute(5); got != 0 {
		t.Error("chỉ có gói thì số tiền khác không đổi được", got)
	}
	for _, bad := range []CreditConfig{{}, {PerAmount: 1}, {Credits: 1}, {PerAmount: -1, Credits: 1}, {Bonuses: []CreditBonus{{1, 1}}, Packages: c.Packages},
		{PerAmount: 1, Credits: 1, Bonuses: []CreditBonus{{1, 1}, {1, 2}}}, {PerAmount: 1, Credits: 1, Bonuses: []CreditBonus{{1, 0}}},
		{Packages: []CreditPackage{{1, 1}, {1, 2}}}, {Packages: []CreditPackage{{1, 0}}}} {
		if bad.validate() == nil {
			t.Errorf("phải từ chối %+v", bad)
		}
	}
}
