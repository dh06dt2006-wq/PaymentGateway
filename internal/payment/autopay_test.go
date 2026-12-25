package payment

import (
	"testing"
	"time"
)

func TestNextRun(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, vnTime)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ every, start, now, want string }{
		{"day", "2026-12-25 09:00", "2026-12-25 09:00", "2026-12-26 09:00"},
		{"day", "2026-12-25 09:00", "2026-12-25 08:59", "2026-12-25 09:00"},
		{"day", "2026-12-25 09:00", "2026-12-30 10:00", "2026-12-31 09:00"}, // ngừng máy: không chạy bù
		{"week", "2026-12-25 09:00", "2026-12-25 09:01", "2027-01-01 09:00"},
		{"month", "2027-01-31 00:30", "2027-01-31 00:30", "2027-02-28 00:30"},
		{"month", "2027-01-31 00:30", "2027-02-28 00:30", "2027-03-31 00:30"},
		{"month", "2027-01-31 00:30", "2028-02-01 00:00", "2028-02-29 00:30"},
		{"month", "2026-12-25 09:00", "2026-12-25 09:00", "2027-01-25 09:00"},
	} {
		a := Autopay{Type: TypeSchedule, Every: c.every, StartAt: at(c.start)}
		if got := a.next(at(c.now)); !got.Equal(at(c.want)) {
			t.Errorf("%+v: %v", c, got.In(vnTime))
		}
	}
}
