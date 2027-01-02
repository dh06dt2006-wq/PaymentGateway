package payos

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

func TestFailures(t *testing.T) {
	ctx := t.Context()
	for _, bad := range []string{"", "x", "0", "-1", "9007199254740992"} {
		if _, err := New().CreatePayment(ctx, cfg, gateway.PaymentRequest{Ref: bad}); err == nil {
			t.Error("nhận mã", bad)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/dut") {
			w.Header().Set("Content-Length", "100") // hứa nhiều hơn gửi
			return
		}
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	p := NewAt(srv.URL)
	for _, path := range []string{"/", "/dut"} {
		if _, err := p.call(ctx, cfg, "GET", path, nil); err == nil {
			t.Error(path)
		}
	}
	if _, err := p.call(ctx, cfg, "POST", "/", func() {}); err == nil {
		t.Error("nội dung không ghi ra JSON được")
	}
	if _, err := p.call(nil, cfg, "GET", "/", nil); err == nil { //nolint:staticcheck
		t.Error("thiếu ctx")
	}
	_, err := serve(t, 500, `{}`, nil).Query(ctx, cfg, gateway.QueryRequest{Ref: ref})
	if r, ok := errors.AsType[*gateway.Rejection](err); !ok || r.Code != "HTTP 500" {
		t.Error(err)
	}
}

// Chữ ký nối key=value không escape: dữ liệu ký đúng mà có thể đọc theo hai cách vẫn phải bị loại.
func TestAmbiguousResponses(t *testing.T) {
	for _, data := range []string{`{"a b":1}`, `{"a":{"b":1}}`, `{"a":"x&status=PAID"}`, `{"a":[[1]]}`, `{"a":[{"b c":1}]}`, `{"a":[{"b":"x&c=1"}]}`, `null`, `[]`} {
		body := `{"code":"00","data":` + data + `,"signature":"x"}`
		if strings.HasPrefix(data, "{") {
			body = signed(t, data)
		}
		if _, err := serve(t, 200, body, nil).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil || !strings.Contains(err.Error(), "không hợp lệ") && !strings.Contains(err.Error(), "thiếu data") {
			t.Errorf("%s: %v", data, err)
		}
	}
	if err := checkResponse(map[string]any{"a": nil, "b": true, "c": []any{"x", nil}}); err != nil {
		t.Error(err)
	}
}

func TestWebhookEdges(t *testing.T) {
	parse := func(body string) (gateway.Result, error) {
		return New().ParseWebhook(cfg, gateway.WebhookRequest{Body: []byte(body)})
	}
	if _, err := parse("x"); err == nil {
		t.Error("không phải JSON")
	}
	const ok = `{"orderCode":1,"amount":5,"description":"","accountNumber":"","reference":"","transactionDateTime":"","currency":"VND","paymentLinkId":"","code":"00","desc":""}`
	if _, err := parse(signed(t, ok)); err != nil {
		t.Error(err)
	}
	for _, r := range [][2]string{{`"amount":5`, `"amount":0`}, {`"code":"00"`, `"code":"01"`}} {
		if _, err := parse(signed(t, strings.Replace(ok, r[0], r[1], 1))); !errors.Is(err, gateway.ErrIgnored) {
			t.Error(r, err)
		}
	}
	for _, r := range [][2]string{{`"amount":5`, `"amount":null`}, {`"desc":""`, `"desc":null`}, {`"desc":""`, `"desc":"","x":true`}} {
		if _, err := parse(signed(t, strings.Replace(ok, r[0], r[1], 1))); err == nil || errors.Is(err, gateway.ErrIgnored) {
			t.Error(r, err)
		}
	}
	for o, want := range map[gateway.Outcome]int{gateway.OutcomeOK: 200, gateway.OutcomeNotFound: 200, gateway.OutcomeError: 500, gateway.OutcomeBadRequest: 400, gateway.OutcomeInvalidSignature: 401} {
		if got := New().WebhookReply(o); got.Status != want || strings.Contains(got.Body, "true") != (want == 200) {
			t.Error(o, got)
		}
	}
}
