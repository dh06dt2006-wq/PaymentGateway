package stripe

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const uid = "card_ABC"

var saved = gateway.Card{Customer: "cus_1", Method: "pm_1"}

// routes trả lời theo "METHOD /đường-dẫn" và ghi lại form hoặc query đã gửi.
func routes(sent map[string]url.Values, m map[string]string) *Provider {
	return NewWith(false, fake(func(r *http.Request) (int, string) {
		b, _ := io.ReadAll(r.Body)
		k := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1")
		v, _ := url.ParseQuery(string(b) + r.URL.RawQuery)
		sent[k] = v
		body, ok := m[k]
		if !ok {
			return 404, `{"error":{"type":"invalid_request_error","code":"resource_missing"}}`
		}
		if code, rest, ok := strings.Cut(body, "|"); ok {
			return map[string]int{"400": 400, "402": 402, "500": 500}[code], rest
		}
		return 200, body
	}))
}

func intent(status, extra string) string {
	return `{"id":"pi_1","object":"payment_intent","status":"` + status + `","amount_received":1999,"currency":"usd","livemode":false,"metadata":{"ref":"` + ref + `"}` + extra + `}`
}

func TestSetupCard(t *testing.T) {
	setup := `{"id":"cs_test_a1","object":"checkout.session","client_reference_id":"` + uid + `","mode":"setup","status":"open","livemode":false,"url":"https://checkout.stripe.com/x"}`
	sent := map[string]url.Values{}
	ses, err := routes(sent, map[string]string{"POST /customers": `{"id":"cus_1"}`, "POST /checkout/sessions": setup}).
		SetupCard(t.Context(), cfg, gateway.CardSetup{Ref: uid, ReturnURL: "https://x/r", CreatedAt: at})
	if v := sent["POST /checkout/sessions"]; err != nil || ses.ID != "cs_test_a1" || v.Get("mode") != "setup" || v.Get("customer") != "cus_1" || v.Get("client_reference_id") != uid || v.Has("line_items[0][quantity]") {
		t.Error(ses, err, v)
	}
	done := strings.Replace(setup, `"open"`, `"complete","customer":"cus_1","setup_intent":{"status":"succeeded","payment_method":{"id":"pm_1","card":{"brand":"visa","last4":"4242","exp_month":8,"exp_year":2030}}}`, 1)
	for body, want := range map[string]gateway.Status{setup: gateway.StatusPending, done: gateway.StatusPaid, strings.Replace(setup, `"open"`, `"expired"`, 1): gateway.StatusFailed,
		strings.Replace(done, "cus_1", "", 1): "", strings.Replace(done, "cs_test_a1", "cs_test_b2", 1): "", strings.Replace(done, `"mode":"setup"`, `"mode":"payment"`, 1): ""} {
		r, err := routes(sent, map[string]string{"GET /checkout/sessions/cs_test_a1": body}).CardResult(t.Context(), cfg, "cs_test_a1")
		if r.Status != want || (err != nil) != (want == "") || want == gateway.StatusPaid && (r.Ref != uid || r.Card != saved || r.Last4 != "4242" || r.ExpYear != 2030) {
			t.Errorf("%s: %+v %v", body, r, err)
		}
	}
	if sent["GET /checkout/sessions/cs_test_a1"].Get("expand[]") != "setup_intent.payment_method" {
		t.Error("thiếu expand")
	}
	if r, err := hook(New(false), cfg, event("checkout.session.completed", done)); err != nil || r.CardSession != "cs_test_a1" || r.Ref != uid || r.Status != "" {
		t.Error(r, err)
	}
}

func TestChargeCard(t *testing.T) {
	const decline = `402|{"error":{"type":"card_error","code":"card_declined","decline_code":"insufficient_funds","payment_intent":{"id":"pi_1"}}}`
	for _, c := range []struct {
		body             string
		want             gateway.Status // rỗng: lỗi
		code             string
		definitelyUnpaid bool
	}{
		{intent("succeeded", ""), gateway.StatusPaid, "succeeded", false},
		{intent("processing", ""), gateway.StatusPending, "processing", false},
		{intent("requires_action", ""), gateway.StatusFailed, "authentication_required", false},
		{decline, gateway.StatusFailed, "insufficient_funds", false},
		{strings.Replace(decline, `,"decline_code":"insufficient_funds"`, "", 1), gateway.StatusFailed, "card_declined", false},
		{`400|{"error":{"type":"invalid_request_error","code":"parameter_missing"}}`, "", "", true},
		{`500|{"error":{"type":"api_error"}}`, "", "", false}, // chưa rõ kết quả
		{strings.Replace(intent("succeeded", ""), ref, "khac", 1), "", "", false},
		{"x", "", "", false},
	} {
		sent := map[string]url.Values{}
		id, r, err := routes(sent, map[string]string{"POST /payment_intents": c.body}).ChargeCard(t.Context(), cfg, req, saved)
		_, rejected := errors.AsType[*gateway.Rejection](err)
		if r.Status != c.want || r.RawCode != c.code || (err != nil) != (c.want == "") || rejected != c.definitelyUnpaid || (err == nil && id != "pi_1") {
			t.Errorf("%s: %q %+v %v", c.body, id, r, err)
		}
		v := sent["POST /payment_intents"]
		if v.Get("off_session") != "true" || v.Get("confirm") != "true" || v.Get("customer") != "cus_1" || v.Get("payment_method") != "pm_1" || v.Get("amount") != "1999" || v.Get("metadata[ref]") != ref {
			t.Error(v)
		}
	}
}

func TestQueryChargeAndRemove(t *testing.T) {
	q := gateway.QueryRequest{Ref: ref, Currency: "USD", CreatedAt: at, Card: saved}
	sent := map[string]url.Values{}
	list := func(items, more string) *Provider {
		return routes(sent, map[string]string{"GET /payment_intents": `{"object":"list","data":[` + items + `],"has_more":` + more + `}`})
	}
	other := strings.Replace(intent("succeeded", ""), ref, "khac", 1)
	if r, err := list(other+","+intent("succeeded", ""), "false").Query(t.Context(), cfg, q); err != nil || r.Status != gateway.StatusPaid || r.Amount != 1999 || r.ProviderTxnID != "pi_1" {
		t.Error(r, err)
	}
	if sent["GET /payment_intents"].Get("customer") != "cus_1" {
		t.Error(sent)
	}
	if r, err := list(other, "false").Query(t.Context(), cfg, q); err != nil || r.Status != gateway.StatusNotFound {
		t.Error(r, err)
	}
	if _, err := list(other, "true").Query(t.Context(), cfg, q); err == nil {
		t.Error("kết luận không có khi danh sách còn trang sau")
	}
	q.ProviderOrderID = "pi_1"
	if r, err := routes(sent, map[string]string{"GET /payment_intents/pi_1": intent("requires_payment_method", `,"last_payment_error":{"code":"card_declined","decline_code":"expired_card"}`)}).Query(t.Context(), cfg, q); err != nil || r.Status != gateway.StatusFailed || r.RawCode != "expired_card" {
		t.Error(r, err)
	}
	const refuse = `400|{"error":{"type":"invalid_request_error"}}`
	for name, c := range map[string]struct {
		m  map[string]string
		ok bool
	}{
		"gỡ được":     {map[string]string{"POST /payment_methods/pm_1/detach": `{"id":"pm_1"}`}, true},
		"không còn":   {nil, true},
		"đã gỡ trước": {map[string]string{"POST /payment_methods/pm_1/detach": refuse, "GET /payment_methods/pm_1": `{"id":"pm_1","customer":null}`}, true},
		"thiếu quyền": {map[string]string{"POST /payment_methods/pm_1/detach": refuse, "GET /payment_methods/pm_1": `{"id":"pm_1","customer":"cus_1"}`}, false},
		"lỗi máy chủ": {map[string]string{"POST /payment_methods/pm_1/detach": "500|x"}, false},
	} {
		if err := routes(sent, c.m).RemoveCard(t.Context(), cfg, saved); (err == nil) != c.ok {
			t.Error(name, err)
		}
	}
}
