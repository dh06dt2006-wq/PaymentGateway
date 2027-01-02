package stripe

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Mất kết nối ở bất kỳ lời gọi nào đều là chưa rõ kết quả, không phải bị từ chối.
func TestFailures(t *testing.T) {
	ctx, p := t.Context(), answer(0, "")
	setup := gateway.CardSetup{Ref: uid, CreatedAt: at}
	refund := gateway.RefundRequest{Ref: "261228000000001", ProviderTxnID: "pi_1"}
	known := refund
	known.ProviderRefundID = "re_1"
	charge := gateway.QueryRequest{Ref: ref, CreatedAt: at, Card: saved}
	chargeKnown := charge
	chargeKnown.ProviderOrderID = "pi_1"
	customer := routes(map[string]url.Values{}, map[string]string{"POST /customers": `{"id":"cus_1"}`}) // rồi 404 ở bước sau
	for name, do := range map[string]func() error{
		"khách":              func() error { _, err := p.SetupCard(ctx, cfg, setup); return err },
		"kết quả lưu thẻ":    func() error { _, err := p.CardResult(ctx, cfg, "cs_test_a1"); return err },
		"trừ thẻ":            func() error { _, _, err := p.ChargeCard(ctx, cfg, req, saved); return err },
		"tra trừ thẻ":        func() error { _, err := p.Query(ctx, cfg, charge); return err },
		"tra trừ thẻ có mã":  func() error { _, err := p.Query(ctx, cfg, chargeKnown); return err },
		"hoàn":               func() error { _, err := p.Refund(ctx, cfg, refund); return err },
		"tra hoàn":           func() error { _, err := p.QueryRefund(ctx, cfg, refund); return err },
		"tra hoàn có mã":     func() error { _, err := p.QueryRefund(ctx, cfg, known); return err },
		"đọc thân bị đứt":    func() error { return NewWith(false, torn{}).call(ctx, cfg, "GET", "/", "", nil, nil) },
		"thiếu ctx":          func() error { return p.call(nil, cfg, "GET", "/", "", nil, nil) }, //nolint:staticcheck
		"mã khách lạ":        func() error { _, err := answer(200, `{"id":"x"}`).SetupCard(ctx, cfg, setup); return err },
		"mã phiên lạ":        func() error { _, err := p.CardResult(ctx, cfg, "../x"); return err },
		"mã thẻ lạ":          func() error { return p.RemoveCard(ctx, cfg, gateway.Card{Method: "../x"}) },
		"thân webhook xấu":   func() error { _, err := hook(p, cfg, event("checkout.session.completed", `"x"`)); return err },
		"thân hoàn tiền xấu": func() error { _, err := hook(p, cfg, event("charge.dispute.created", `"x"`)); return err },
	} {
		err := do()
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected || errors.Is(err, gateway.ErrIgnored) {
			t.Error(name, err)
		}
	}
	// Còn đây là chắc chắn chưa làm gì.
	wrong := refund
	wrong.ProviderTxnID = "ch_1"
	for name, do := range map[string]func() error{
		"chưa có webhook":  func() error { _, err := p.SetupCard(ctx, config("sk_test_a", ""), setup); return err },
		"phiên bị từ chối": func() error { _, err := customer.SetupCard(ctx, cfg, setup); return err },
		"khoá thử":         func() error { _, err := New(true).Refund(ctx, cfg, refund); return err },
		"không có khoản":   func() error { _, err := p.Refund(ctx, cfg, wrong); return err },
	} {
		if _, rejected := errors.AsType[*gateway.Rejection](do()); !rejected {
			t.Error(name)
		}
	}
	if err := New(true).call(ctx, cfg, "GET", "/", "", nil, nil); err == nil || !strings.Contains(err.Error(), "APP_ENV") {
		t.Error("production không được gọi bằng khoá thử", err)
	}
	if checkWebhookSecret("x") == nil || checkWebhookSecret("whsec_a") != nil {
		t.Error("whsec_")
	}
	if s := (&cardError{code: "expired_card"}).Error(); s != "thẻ bị từ chối: expired_card" {
		t.Error(s)
	}
	for o, want := range map[gateway.Outcome]int{gateway.OutcomeOK: 200, gateway.OutcomeNotFound: 200, gateway.OutcomeError: 500, gateway.OutcomeBadRequest: 400, gateway.OutcomeInvalidSignature: 400} {
		if got := p.WebhookReply(o).Status; got != want {
			t.Error(o, got)
		}
	}
}

// torn trả lời rồi đứt giữa chừng.
type torn struct{}

func (torn) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
}

func TestOddAnswers(t *testing.T) {
	ctx := t.Context()
	charge := func(body string) (gateway.Result, error) {
		_, r, err := answer(200, body).ChargeCard(ctx, cfg, req, saved)
		return r, err
	}
	for _, body := range []string{intent("la", ""), strings.Replace(intent("succeeded", ""), "1999", "0", 1)} {
		if r, err := charge(body); err == nil {
			t.Error(r)
		}
	}
	if r, err := charge(intent("canceled", `,"last_payment_error":{"code":"card_declined"}`)); err != nil || r.Status != gateway.StatusFailed || r.RawCode != "card_declined" {
		t.Error(r, err)
	}
	setup := func(status, extra string) string {
		return `{"id":"cs_test_a1","object":"checkout.session","client_reference_id":"` + uid + `","mode":"setup","status":"` + status + `","customer":"cus_1","url":"http://x"` + extra + `}`
	}
	sent := map[string]url.Values{}
	if _, err := routes(sent, map[string]string{"POST /customers": `{"id":"cus_1"}`, "POST /checkout/sessions": setup("open", "")}).SetupCard(ctx, cfg, gateway.CardSetup{Ref: uid, CreatedAt: at}); err == nil {
		t.Error("chuyển khách sang link không phải https")
	}
	result := func(extra string) (gateway.CardResult, error) {
		return answer(200, setup("complete", extra)).CardResult(ctx, cfg, "cs_test_a1")
	}
	if r, err := result(`,"setup_intent":"seti_1"`); err == nil {
		t.Error(r)
	}
	if r, err := result(`,"setup_intent":{"status":"processing"}`); err != nil || r.Status != gateway.StatusPending {
		t.Error(r, err)
	}
	r := gateway.RefundRequest{Ref: "261228000000001", ProviderTxnID: "pi_1", Amount: 500, Currency: "USD"}
	body := strings.Replace(refundJSON("failed"), `"status"`, `"failure_reason":"expired_or_canceled_card","status"`, 1)
	if res, err := answer(200, body).Refund(ctx, cfg, r); err != nil || res.Status != gateway.StatusFailed || res.RawCode != "expired_or_canceled_card" {
		t.Error(res, err)
	}
}
