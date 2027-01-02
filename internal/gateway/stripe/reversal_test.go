package stripe

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

func TestReversalWebhook(t *testing.T) {
	for typ := range reversalEvents {
		if r, err := hook(New(false), cfg, event(typ, `{"id":"x","payment_intent":"pi_1"}`)); err != nil || !r.Reversal || r.ProviderTxnID != "pi_1" || r.Status != "" {
			t.Error(typ, r, err)
		}
	}
	if r, err := hook(New(false), cfg, event("refund.updated", `{"id":"x","payment_intent":null}`)); !errors.Is(err, gateway.ErrIgnored) || r.Reversal {
		t.Error("lần hoàn không thuộc PaymentIntent nào phải bỏ qua", r, err)
	}
	if _, err := hook(New(false), cfg, event("refund.updated", `[]`)); err == nil {
		t.Error("chấp nhận nội dung sai dạng")
	}
}

func TestReversals(t *testing.T) {
	req := gateway.ReversalRequest{Ref: ref, ProviderTxnID: "pi_1", Currency: "USD"}
	list := func(items string) string { return `{"object":"list","has_more":false,"data":[` + items + `]}` }
	dispute := func(status string) string {
		return `{"id":"dp_1","object":"dispute","amount":700,"currency":"usd","payment_intent":"pi_1","reason":"fraudulent","status":"` + status + `","evidence_details":{"due_by":1800000000}}`
	}
	ask := func(refunds, disputes string) (gateway.Reversals, error, map[string]url.Values) {
		sent := map[string]url.Values{}
		v, err := routes(sent, map[string]string{"GET /refunds": refunds, "GET /disputes": disputes}).Reversals(t.Context(), cfg, req)
		return v, err, sent
	}
	v, err, sent := ask(list(refundJSON("failed")), list(dispute("needs_response")))
	if err != nil || len(v.Refunds) != 1 || v.Refunds[0] != (gateway.SeenRefund{ID: "re_1", Ref: "261228000000001", Amount: 500, Status: gateway.StatusFailed, RawCode: "failed"}) {
		t.Error(v, err)
	}
	if d := v.Disputes; len(d) != 1 || d[0].ID != "dp_1" || d[0].Amount != 700 || d[0].Currency != "USD" || d[0].Reason != "fraudulent" || d[0].RespondBy.Unix() != 1800000000 {
		t.Error(d)
	}
	for _, k := range []string{"GET /refunds", "GET /disputes"} {
		if sent[k].Get("payment_intent") != "pi_1" {
			t.Error(k, sent)
		}
	}
	for status, want := range map[string]gateway.DisputeStatus{"warning_needs_response": gateway.DisputeInquiry, "warning_under_review": gateway.DisputeInquiry, "warning_closed": gateway.DisputeClosed,
		"prevented": gateway.DisputeClosed, "won": gateway.DisputeWon, "lost": gateway.DisputeLost, "needs_response": gateway.DisputeOpen, "under_review": gateway.DisputeOpen, "trang-thai-moi": gateway.DisputeOpen} {
		if v, err, _ := ask(list(""), list(dispute(status))); err != nil || v.Disputes[0].Status != want {
			t.Error(status, v, err)
		}
	}
	// Khoá thiếu quyền đọc khiếu nại thì vẫn nhận được phần hoàn tiền, kèm lỗi.
	if v, err, _ := ask(list(refundJSON("succeeded")), `403|{"error":{"type":"invalid_request_error","code":"x"}}`); err == nil || len(v.Refunds) != 1 {
		t.Error(v, err)
	}
	if v, err, _ := ask(`500|{}`, list(dispute("won"))); err == nil || len(v.Disputes) != 1 {
		t.Error(v, err)
	}
	more := strings.Replace(list(""), "false", "true", 1)
	for name, c := range map[string][2]string{
		"hoàn: còn trang sau": {more, list("")}, "khiếu nại: còn trang sau": {list(""), more},
		"hoàn: khoản khác":      {list(strings.Replace(refundJSON("succeeded"), "pi_1", "pi_2", 1)), list("")},
		"hoàn: số tiền âm":      {list(strings.Replace(refundJSON("succeeded"), "500", "-5", 1)), list("")},
		"khiếu nại: khoản khác": {list(""), list(strings.Replace(dispute("won"), "pi_1", "pi_2", 1))},
	} {
		if v, err, _ := ask(c[0], c[1]); err == nil || len(v.Refunds)+len(v.Disputes) != 0 {
			t.Error("chấp nhận", name, v, err)
		}
	}
	req.ProviderTxnID = "../x"
	if _, err, _ := ask(list(""), list("")); err == nil {
		t.Error("chấp nhận mã lạ")
	}
}
