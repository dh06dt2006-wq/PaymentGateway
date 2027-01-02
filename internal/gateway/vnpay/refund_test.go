package vnpay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var refundReq = gateway.RefundRequest{Ref: "261228000000001", PaymentRef: ref, ProviderTxnID: "14422574", Amount: 30000, Paid: 100000, Currency: "VND", PaymentCreatedAt: created}

func refundAnswer(edit func(map[string]string)) string {
	m := map[string]string{"vnp_ResponseId": "RES1", "vnp_Command": "refund", "vnp_ResponseCode": "00", "vnp_Message": "OK", "vnp_TmnCode": "TESTTMN1", "vnp_TxnRef": ref,
		"vnp_Amount": "3000000", "vnp_BankCode": "NCB", "vnp_PayDate": "20261228100001", "vnp_TransactionNo": "14500001", "vnp_TransactionType": "03",
		"vnp_TransactionStatus": "05", "vnp_OrderInfo": "Hoan tien " + ref}
	if edit != nil {
		edit(m)
	}
	fields := []string{"vnp_ResponseId", "vnp_Command", "vnp_ResponseCode", "vnp_Message", "vnp_TmnCode", "vnp_TxnRef", "vnp_Amount", "vnp_BankCode", "vnp_PayDate",
		"vnp_TransactionNo", "vnp_TransactionType", "vnp_TransactionStatus", "vnp_OrderInfo"}
	if m["vnp_Command"] == "querydr" {
		fields = append(fields, "vnp_PromotionCode", "vnp_PromotionAmount")
	}
	if m["vnp_SecureHash"] == "" {
		m["vnp_SecureHash"] = mac(key, join(m, fields...))
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func serve(t *testing.T, body string, sent *map[string]string) gateway.Config {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent != nil {
			json.NewDecoder(r.Body).Decode(sent)
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return config(srv.URL)
}

// Hai chữ ký mẫu tính bằng openssl từ chuỗi viết tay theo tài liệu "API querydr, refund" của VNPAY.
func TestRefund(t *testing.T) {
	var sent map[string]string
	ok := refundAnswer(func(m map[string]string) {
		m["vnp_SecureHash"] = "2f6868d271f514773567f51d387b5198aa617d12eaaf6b77578b16e31509fd03832f292033548ea7186e1d2080e5b2d31eb2fe74b242bbd5ce511880f4a53216"
	})
	res, err := New(false).refund(t.Context(), serve(t, ok, &sent), refundReq, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC))
	if err != nil || res.Status != gateway.StatusPending || res.ProviderRefundID != "14500001" {
		t.Fatal(res, err)
	}
	if sent["vnp_SecureHash"] != "1b823d505aff4539d7176015557e34c6d2de77987ae39e3e2dfb286a398caa4c7585bfe8a20fe42c92bd89cf66615001ff8ed6f54e8287d467a97d51fbf17422" || sent["vnp_TransactionType"] != "03" {
		t.Error(sent)
	}

	full := refundReq
	full.Amount = full.Paid
	New(false).refund(t.Context(), serve(t, "{}", &sent), full, created)
	if sent["vnp_TransactionType"] != "02" {
		t.Error("hoàn toàn phần phải là loại 02", sent)
	}

	for status, want := range map[string]gateway.Status{"00": gateway.StatusPaid, "06": gateway.StatusPending, "09": gateway.StatusFailed, "04": "", "": ""} {
		body := refundAnswer(func(m map[string]string) { m["vnp_TransactionStatus"] = status })
		if res, err := New(false).refund(t.Context(), serve(t, body, nil), refundReq, created); (err != nil) != (want == "") || res.Status != want {
			t.Error(status, res, err)
		}
	}
	for code, definite := range map[string]bool{"02": true, "03": true, "91": true, "95": true, "97": true, "94": false, "99": false, "": false} {
		_, err := New(false).refund(t.Context(), serve(t, `{"vnp_ResponseCode":"`+code+`"}`, nil), refundReq, created)
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected != definite {
			t.Error("mã", code, err)
		}
	}
	for name, edit := range map[string]func(map[string]string){
		"sai chữ ký":     func(m map[string]string) { m["vnp_SecureHash"] = "00" },
		"giao dịch khác": func(m map[string]string) { m["vnp_TxnRef"] = "1" },
		"số tiền khác":   func(m map[string]string) { m["vnp_Amount"] = "100" },
	} {
		_, err := New(false).refund(t.Context(), serve(t, refundAnswer(edit), nil), refundReq, created)
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected {
			t.Error(name, err)
		}
	}
}

func TestQueryRefund(t *testing.T) {
	r := refundReq
	if _, err := New(false).QueryRefund(t.Context(), config(apiURL), r); err == nil {
		t.Error("không có mã hoàn thì không được kết luận")
	}
	r.ProviderRefundID = "14500001"
	lookup := func(edit func(map[string]string)) (gateway.RefundResult, error) {
		body := refundAnswer(func(m map[string]string) { m["vnp_Command"], m["vnp_TransactionStatus"] = "querydr", "00"; edit(m) })
		p := New(false)
		cfg := serve(t, body, nil)
		a, err := p.lookup(t.Context(), cfg, r.PaymentRef, r.PaymentCreatedAt, "REQ1", created)
		if err != nil {
			return gateway.RefundResult{}, err
		}
		return matchRefund(a, r)
	}
	if res, err := lookup(func(map[string]string) {}); err != nil || res.Status != gateway.StatusPaid {
		t.Error(res, err)
	}
	for name, edit := range map[string]func(map[string]string){
		"trả về khoản thu gốc": func(m map[string]string) { m["vnp_TransactionType"] = "01" },
		"lần hoàn khác":        func(m map[string]string) { m["vnp_TransactionNo"] = "1" },
		"số tiền khác":         func(m map[string]string) { m["vnp_Amount"] = "1" },
	} {
		if res, err := lookup(edit); err == nil {
			t.Error("kết luận nhầm:", name, res)
		}
	}
	if _, err := matchRefund(nil, r); err == nil {
		t.Error("VNPAY báo không có giao dịch mà vẫn kết luận")
	}
	// Sau khi hoàn, truy vấn khoản thu gốc trả về giao dịch hoàn.
	body := refundAnswer(func(m map[string]string) { m["vnp_Command"] = "querydr" })
	q := gateway.QueryRequest{Ref: ref, Amount: 100000, CreatedAt: created, Refunded: 30000}
	if res, err := New(false).query(t.Context(), serve(t, body, nil), q, "REQ1", created); err != nil || res.Status != gateway.StatusPaid || res.Amount != 100000 {
		t.Error(res, err)
	}
	// Hoàn nhiều hơn phần hệ thống đã biết: có người hoàn trên trang của VNPAY. 02 là hoàn hết, 03 là hoàn một phần.
	for _, c := range []struct {
		typ   string
		known int64
		want  bool
	}{{"02", 0, true}, {"02", 30000, true}, {"02", 100000, false}, {"03", 0, true}, {"03", 30000, false}} {
		q.Refunded = c.known
		body := refundAnswer(func(m map[string]string) { m["vnp_Command"], m["vnp_TransactionType"] = "querydr", c.typ })
		if _, err := New(false).query(t.Context(), serve(t, body, nil), q, "REQ1", created); errors.Is(err, gateway.ErrReversed) != c.want || (err != nil) != c.want {
			t.Error(c, err)
		}
	}
}
