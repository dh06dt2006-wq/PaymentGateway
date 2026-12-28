package web

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// Tài liệu là hợp đồng với plugin, nên lệch với code là lỗi.
func TestOpenAPIMatchesCode(t *testing.T) {
	raw, err := os.ReadFile("../../docs/api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	type operation struct {
		OperationID string `json:"operationId"`
		Scope       string `json:"x-scope"`
	}
	var doc struct {
		Paths      map[string]map[string]json.RawMessage
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`"#/components/schemas/(\w+)"`).FindAllSubmatch(raw, -1) {
		if _, ok := doc.Components.Schemas[string(m[1])]; !ok {
			t.Errorf("$ref tới schema không có: %s", m[1])
		}
	}

	documented := map[string]string{}
	for path, ops := range doc.Paths {
		for method, b := range ops {
			var o operation
			if method == "parameters" {
				continue
			}
			if err := json.Unmarshal(b, &o); err != nil || o.OperationID == "" {
				t.Error(method, path, err)
			}
			documented[strings.ToUpper(method)+" "+path] = o.Scope
		}
	}
	served := map[string]string{"GET /connect": "", "POST /connect/token": ""} // không dùng API key
	for _, r := range (&server{}).api() {
		// Chế độ giữ số dư tắt mặc định và không thuộc hợp đồng dành cho plugin.
		if !strings.Contains(r.pattern, "/topups") && !strings.Contains(r.pattern, "/wallets") {
			served[r.pattern] = cmp.Or(r.scope, "checkout:create, hoặc card:charge khi có card_id")
		}
	}
	if len(served) < 10 || !maps.Equal(served, documented) {
		t.Errorf("code: %v\ntài liệu: %v", served, documented)
	}

	for name, v := range map[string]any{"PaymentRequest": payment.PaymentRequest{}, "CreditRequest": payment.CreditRequest{}, "Connected": payment.Connected{}, "Credit": payment.Credit{},
		"Payment": payment.PaymentView{}, "Refund": payment.GatewayRefund{}, "RefundRequest": payment.GatewayRefundRequest{}, "NextAction": payment.NextAction{}, "CreditRule": payment.CreditRule{}, "Card": payment.Card{}, "CardRequest": payment.CardRequest{},
		"Autopay": payment.Autopay{}, "AutopayRequest": payment.AutopayRequest{}, "Transaction": payment.View{}} {
		all, always := jsonFields(reflect.TypeOf(v))
		s := doc.Components.Schemas[name]
		if got := slices.Sorted(maps.Keys(s.Properties)); !slices.Equal(got, all) {
			t.Errorf("%s: tài liệu %v, code %v", name, got, all)
		}
		if !strings.HasSuffix(name, "Request") && !slices.Equal(slices.Sorted(slices.Values(s.Required)), always) {
			t.Errorf("%s: required %v, code luôn trả %v", name, s.Required, always)
		}
	}
}

func jsonFields(t reflect.Type) (all, always []string) {
	for f := range t.Fields() {
		if f.Anonymous {
			a, b := jsonFields(f.Type)
			all, always = append(all, a...), append(always, b...)
			continue
		}
		name, opt, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		all = append(all, name)
		if opt != "omitempty" {
			always = append(always, name)
		}
	}
	slices.Sort(all)
	slices.Sort(always)
	return all, always
}
