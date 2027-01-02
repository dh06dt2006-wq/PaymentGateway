package web

import (
	"encoding/json"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Khoản nạp của bản có ví còn dở lúc nâng cấp: tiền về vẫn phải ghi nhận và báo cho merchant.
func TestLegacyTopupStillReported(t *testing.T) {
	m := setup(t).merchant("a")
	m.exec(`UPDATE merchants SET webhook_url='https://shop.example/hook' WHERE id=$1`, m.id)
	for _, ref := range []string{"260101000000001", "260101000000002"} {
		m.exec(`INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, expires_at) VALUES ($1,$2,$3,$3,'khach-cu',5000,'VND',now()+interval '1 hour')`, m.id, m.channel.ID, ref)
	}
	m.pay("260101000000001", gateway.StatusPaid, 5000)
	m.pay("260101000000002", gateway.StatusPaid, 400)
	for typ, want := range map[string]float64{"topup.paid": 5000, "topup.review": 400} {
		var raw string
		m.scan(&raw, `SELECT payload FROM outbox WHERE type=$1`, typ)
		var e struct{ Data map[string]any }
		if err := json.Unmarshal([]byte(raw), &e); err != nil || e.Data["account_ref"] != "khach-cu" || e.Data["paid_amount"] != want {
			t.Error(typ, raw, err)
		}
	}
	var n int
	if m.scan(&n, `SELECT count(*) FROM wallets`); n != 0 {
		t.Error("không còn ai được ghi vào ví")
	}
}
