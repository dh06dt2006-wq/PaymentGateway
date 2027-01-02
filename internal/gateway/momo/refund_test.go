package momo

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Thứ tự ký theo mã nguồn gói npm momo-payment 0.2.2; chữ ký mẫu tính bằng openssl từ chuỗi viết tay.
func TestRefund(t *testing.T) {
	r := gateway.RefundRequest{Ref: "261228000000001", PaymentRef: ref, ProviderTxnID: "4088878653", Amount: 30000, Paid: 50000, Currency: "VND"}
	const ok = `{"partnerCode":"MOMOTEST","orderId":"R261228000000001","requestId":"R261228000000001","amount":30000,"transId":4088879999,"resultCode":0}`
	var sent map[string]any
	var path string
	p := NewWith(false, fake(func(q *http.Request) (int, string) {
		path = q.URL.Path
		json.NewDecoder(q.Body).Decode(&sent)
		return 200, ok
	}))
	res, err := p.Refund(t.Context(), cfg, r)
	if err != nil || res.Status != gateway.StatusPaid || res.ProviderRefundID != "4088879999" || path != "/v2/gateway/api/refund" {
		t.Fatal(res, err, path)
	}
	if sent["signature"] != "ba3cff6d24f0ce7360e9e47657f4eff69e839e8d2accf1543e9613e58bbb2225" || sent["transId"] != 4088878653.0 || sent["amount"] != 30000.0 {
		t.Error(sent)
	}
	if res, err := p.QueryRefund(t.Context(), cfg, r); err != nil || res.Status != gateway.StatusPaid || path != "/v2/gateway/api/refund/query" || sent["orderId"] != "R261228000000001" {
		t.Error(res, err, path, sent)
	}
	code := func(c string) *Provider {
		return answer(200, strings.Replace(ok, `"resultCode":0`, `"resultCode":`+c, 1))
	}
	for c, definite := range map[string]bool{"13": true, "22": true, "42": true, "1081": true, "1088": true, "1080": false, "40": false, "41": false, "99": false, "10": false} {
		_, err := code(c).Refund(t.Context(), cfg, r)
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected != definite {
			t.Error("mã", c, err)
		}
	}
	for c, want := range map[string]gateway.Status{"0": gateway.StatusPaid, "7002": gateway.StatusPending, "42": gateway.StatusNotFound, "1088": gateway.StatusFailed, "1080": "", "11": "", "99": ""} {
		if res, err := code(c).QueryRefund(t.Context(), cfg, r); (err != nil) != (want == "") || res.Status != want {
			t.Error("tra mã", c, res, err)
		}
	}
	for name, body := range map[string]string{"lần khác": strings.Replace(ok, `"orderId":"R261228000000001"`, `"orderId":"R1"`, 1), "số tiền khác": strings.Replace(ok, "30000", "1", 1)} {
		for _, f := range []func() (gateway.RefundResult, error){
			func() (gateway.RefundResult, error) { return answer(200, body).Refund(t.Context(), cfg, r) },
			func() (gateway.RefundResult, error) { return answer(200, body).QueryRefund(t.Context(), cfg, r) },
		} {
			_, err := f()
			if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected {
				t.Error(name, err)
			}
		}
	}
	// Khoản đã hoàn qua hệ thống này vẫn được nhận là đã thu.
	paid := `{"partnerCode":"MOMOTEST","orderId":"261225000000001","amount":50000,"transId":4088878653,"resultCode":0,"refundTrans":[{"amount":30000}]}`
	if res, err := answer(200, paid).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref, Refunded: 30000}); err != nil || res.Amount != 50000 {
		t.Error(res, err)
	}
}

// Hoàn trên trang MoMo: danh sách hoàn có nhiều tiền hơn phần hệ thống đã biết.
func TestQueryReversed(t *testing.T) {
	ask := func(refunds string, known int64) error {
		body := `{"partnerCode":"MOMOTEST","orderId":"261225000000001","amount":50000,"transId":4088878653,"resultCode":0,"refundTrans":[` + refunds + `]}`
		_, err := NewWith(false, fake(func(*http.Request) (int, string) { return 200, body })).query(t.Context(), cfg, gateway.QueryRequest{Ref: ref, Refunded: known}, "REQ1")
		return err
	}
	const one = `{"orderId":"r1","amount":20000,"resultCode":0}`
	for _, c := range []struct {
		refunds  string
		known    int64
		reversed bool
	}{{one, 0, true}, {one, 20000, false}, {one + "," + one, 20000, true}, {`{"amount":20000,"resultCode":1080}`, 0, false}, {`{"amount":"x"}`, 90000, true}} {
		if err := ask(c.refunds, c.known); errors.Is(err, gateway.ErrReversed) != c.reversed || (err != nil) != c.reversed {
			t.Error(c, err)
		}
	}
}
