package mock

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Trang giả lập: mỗi nút gửi đúng kết quả về URL webhook; máy chủ nhận bị hỏng thì người bấm phải thấy.
func TestPages(t *testing.T) {
	ctx, cfg := t.Context(), gateway.NewConfig(map[string]string{"secret": "s"})
	var got []gateway.Result
	code := 200
	p := New("http://x")
	hooks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		res, err := p.ParseWebhook(cfg, gateway.WebhookRequest{Header: r.Header, Body: b})
		if err != nil {
			t.Error(err)
		}
		got = append(got, res)
		w.WriteHeader(code)
	}))
	defer hooks.Close()
	mux := http.NewServeMux()
	mux.Handle("/mock/pay/{ref}", p)
	do := func(method, ref string, form ...string) (int, string, string) {
		v := url.Values{}
		for i := 0; i < len(form); i += 2 {
			v.Set(form[i], form[i+1])
		}
		r := httptest.NewRequest(method, "/mock/pay/"+ref, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Location"), w.Body.String()
	}
	pay := func(ref string) {
		if _, err := p.CreatePayment(ctx, cfg, gateway.PaymentRequest{Ref: ref, Amount: 1000, Currency: "VND", NotifyURL: hooks.URL, ReturnURL: "http://shop"}); err != nil {
			t.Fatal(err)
		}
	}
	last := func() gateway.Result { return got[len(got)-1] }

	if c, _, _ := do("GET", "la"); c != 404 {
		t.Error(c)
	}
	for action, want := range map[string]struct {
		status gateway.Status
		amount int64
		hooks  int
	}{"paid": {gateway.StatusPaid, 1000, 1}, "silent": {gateway.StatusPaid, 1000, 0}, "short": {gateway.StatusPaid, 500, 1}, "failed": {gateway.StatusFailed, 1000, 1}} {
		got = nil
		pay(action)
		if c, _, body := do("GET", action); c != 200 || !strings.Contains(body, "Trả thiếu") {
			t.Error(c, body)
		}
		if c, to, _ := do("POST", action, "action", action); c != 303 || to != "http://shop" || len(got) != want.hooks {
			t.Error(action, c, to, got)
		}
		if r, err := p.Query(ctx, cfg, gateway.QueryRequest{Ref: action}); err != nil || r.Status != want.status || r.Amount != want.amount {
			t.Error(action, r, err)
		}
	}
	if v, err := p.Reversals(ctx, cfg, gateway.ReversalRequest{Ref: "paid"}); err != nil || v.Refunds != nil || v.Disputes != nil {
		t.Error(v, err)
	}
	if c, _, _ := do("POST", "failed", "action", "la"); c != 400 {
		t.Error(c)
	}
	// Đã trả: trang đổi sang các việc xảy ra sau đó.
	if _, _, body := do("GET", "paid"); !strings.Contains(body, "khiếu nại") {
		t.Error(body)
	}
	for _, action := range []string{"refund", "dispute", "won", "lost"} {
		if c, to, _ := do("POST", "paid", "action", action); c != 303 || to != "/mock/pay/paid" || !last().Reversal {
			t.Error(action, c, to, last())
		}
	}
	v, err := p.Reversals(ctx, cfg, gateway.ReversalRequest{Ref: "paid"})
	if err != nil || len(v.Refunds) != 1 || v.Refunds[0].Amount != 500 || len(v.Disputes) != 1 || v.Disputes[0].Status != "lost" {
		t.Error(v, err)
	}
	if c, _, _ := do("POST", "paid", "action", "la"); c != 400 {
		t.Error(c)
	}

	card := func(ref string) {
		if s, err := p.SetupCard(ctx, cfg, gateway.CardSetup{Ref: ref, NotifyURL: hooks.URL, ReturnURL: "http://shop/the"}); err != nil || s.ID != "MOCK-"+ref {
			t.Fatal(s, err)
		}
	}
	card("the")
	if _, _, body := do("GET", "the"); !strings.Contains(body, "Lưu thẻ 4242") {
		t.Error(body)
	}
	n := len(got)
	if c, to, _ := do("POST", "the", "method", ""); c != 303 || to != "http://shop/the" || len(got) != n {
		t.Error("quay lại mà không lưu", c, to)
	}
	if c, _, _ := do("POST", "the", "method", CardOK); c != 303 || last().CardSession != "MOCK-the" {
		t.Error(c, last())
	}
	if r, err := p.CardResult(ctx, cfg, "MOCK-the"); err != nil || r.Last4 != "4242" {
		t.Error(r, err)
	}

	code = 500
	pay("hong")
	card("thehong")
	for _, v := range [][]string{{"hong", "action", "paid"}, {"paid", "action", "won"}, {"thehong", "method", CardOK}} {
		if c, _, body := do("POST", v[0], v[1:]...); c != 502 || !strings.Contains(body, "500") {
			t.Error(v, c, body)
		}
	}
	for _, url := range []string{"http://127.0.0.1:1", "http://\x7f"} {
		if p.send(ctx, url, nil, nil) == nil {
			t.Error(url)
		}
	}
}

// Các kiểu hỏng giả lập phải giống cổng thật: từ chối là chắc chắn chưa làm, lỗi khác là chưa rõ.
func TestModes(t *testing.T) {
	ctx, cfg, p := context.Background(), gateway.NewConfig(map[string]string{"secret": "s"}), New("")
	kind := func(err error) string {
		if _, ok := errors.AsType[*gateway.Rejection](err); ok {
			return "từ chối"
		} else if err != nil {
			return "chưa rõ"
		}
		return ""
	}
	for m, want := range map[string][2]string{CardOK: {"", "paid"}, CardDecline: {"", "failed"}, CardExpired: {"", "failed"}, CardTimeout: {"chưa rõ", "paid"}, CardLost: {"chưa rõ", "not_found"}, "la": {"từ chối", "not_found"}} {
		_, _, err := p.ChargeCard(ctx, cfg, gateway.PaymentRequest{Ref: m}, gateway.Card{Method: m})
		if r, _ := p.Query(ctx, cfg, gateway.QueryRequest{Ref: m}); kind(err) != want[0] || string(r.Status) != want[1] {
			t.Error(m, err, r.Status)
		}
	}
	for m, want := range map[RefundMode][2]string{RefundOK: {"", "paid"}, RefundReject: {"từ chối", "not_found"}, RefundPending: {"", "failed"}, RefundTimeout: {"chưa rõ", "paid"}, RefundLost: {"chưa rõ", "not_found"}} {
		p.SetRefund(m)
		r := gateway.RefundRequest{Ref: "r" + string(m)}
		_, err := p.Refund(ctx, cfg, r)
		p.FinishRefund(gateway.StatusFailed)
		if got, _ := p.QueryRefund(ctx, cfg, r); kind(err) != want[0] || string(got.Status) != want[1] {
			t.Error(m, err, got)
		}
	}
	p.SetRefund(RefundOK)
	if _, err := p.Refund(ctx, cfg, gateway.RefundRequest{Ref: "r"}); err == nil {
		t.Error("một lần hoàn bị gửi hai lần thì bài thử phải lộ ra")
	}
	down := errors.New("sập")
	p.FailCreate("s", down)
	_, e1 := p.CreatePayment(ctx, cfg, gateway.PaymentRequest{})
	p.FailQuery(CardOK, down)
	_, e2 := p.Query(ctx, cfg, gateway.QueryRequest{Ref: CardOK})
	p.FailReversals(CardOK, down)
	_, e3 := p.Reversals(ctx, cfg, gateway.ReversalRequest{Ref: CardOK})
	_, e4 := p.CardResult(ctx, cfg, "la")
	for i, err := range []error{e1, e2, e3, e4} {
		if err == nil {
			t.Error(i)
		}
	}
	if p.SaveCard("la", CardOK) || p.RemoveCard(ctx, cfg, gateway.Card{Customer: "C"}) != nil || p.Removed[0] != "C" {
		t.Error("thẻ")
	}
	p.SetStatus("la", gateway.StatusPaid, 1)
	body, h := Sign("s", "x", gateway.StatusPaid, 1, "VND")
	if _, err := p.ParseWebhook(gateway.NewConfig(map[string]string{"secret": "khac"}), gateway.WebhookRequest{Header: h, Body: body}); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error(err)
	}
	if _, err := p.ParseWebhook(cfg, gateway.WebhookRequest{Header: header("s", []byte("x")), Body: []byte("x")}); err == nil {
		t.Error("không phải JSON")
	}
	for o, want := range map[gateway.Outcome]int{gateway.OutcomeOK: 200, gateway.OutcomeError: 500, gateway.OutcomeInvalidSignature: 401, gateway.OutcomeBadRequest: 400, gateway.OutcomeNotFound: 404} {
		if got := p.WebhookReply(o).Status; got != want {
			t.Error(o, got)
		}
	}
	if p.Info().Code != "mock" {
		t.Error("mã cổng")
	}
}
