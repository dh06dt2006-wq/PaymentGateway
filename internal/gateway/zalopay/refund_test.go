package zalopay

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

func TestRefund(t *testing.T) {
	r := gateway.RefundRequest{Ref: "261228000000001", PaymentRef: ref, ProviderTxnID: "261225000000389", Amount: 30000, Paid: 50000, Currency: "VND"}
	var target, sent string
	res, err := record(`{"return_code":1,"sub_return_code":1,"refund_id":777}`, &target, &sent).Refund(t.Context(), cfg, r)
	if err != nil || res.Status != gateway.StatusPending || res.ProviderRefundID != "777" || target != "POST "+testURL+"/v2/refund" {
		t.Fatal("ZaloPay chỉ xác nhận đã nhận, chưa phải đã hoàn", res, err, target)
	}
	var m struct {
		MRefundID string `json:"m_refund_id"`
		TxnID     string `json:"zp_trans_id"`
		Amount    int64
		Timestamp int64
		MAC       string
	}
	json.Unmarshal([]byte(sent), &m)
	if m.MRefundID != "261228_2553_000000001" || m.TxnID != "261225000000389" || m.Amount != 30000 ||
		m.MAC != mac("KEY1", fmt.Sprintf("2553|261225000000389|30000|Hoan tien 261225000000001|%d", m.Timestamp)) {
		t.Error(sent)
	}
	if res, err := record(`{"return_code":1,"sub_return_code":1}`, &target, &sent).QueryRefund(t.Context(), cfg, r); err != nil || res.Status != gateway.StatusPaid || target != "POST "+testURL+"/v2/query_refund" {
		t.Error(res, err, target)
	}
	json.Unmarshal([]byte(sent), &m)
	if m.MAC != mac("KEY1", fmt.Sprintf("2553|261228_2553_000000001|%d", m.Timestamp)) {
		t.Error(sent)
	}
	for sub, definite := range map[int]bool{-13: true, -101: true, -402: true, -999: true, -32: true, -500: false, -1: false, 0: false} {
		_, err := answer(200, fmt.Sprintf(`{"return_code":2,"sub_return_code":%d}`, sub)).Refund(t.Context(), cfg, r)
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected != definite {
			t.Error("mã", sub, err)
		}
	}
	for _, c := range []struct {
		code, sub int
		want      gateway.Status // rỗng: phải báo lỗi, không kết luận
	}{{3, 3, gateway.StatusPending}, {2, -1, gateway.StatusPending}, {2, -16, gateway.StatusPending}, {2, -13, gateway.StatusFailed}, {2, -14, gateway.StatusFailed},
		{2, -101, gateway.StatusNotFound}, {2, -402, ""}, {2, -429, ""}, {2, -500, ""}, {2, 0, ""}, {0, 0, ""}} {
		res, err := answer(200, fmt.Sprintf(`{"return_code":%d,"sub_return_code":%d}`, c.code, c.sub)).QueryRefund(t.Context(), cfg, r)
		if (err != nil) != (c.want == "") || res.Status != c.want {
			t.Errorf("%+v: %+v %v", c, res, err)
		}
	}
}
