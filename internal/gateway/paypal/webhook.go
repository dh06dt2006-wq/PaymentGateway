package paypal

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var certRE = regexp.MustCompile(`^/v1/notifications/certs/CERT-[A-Za-z0-9-]{1,100}$`)

const maxCerts = 32

// verify kiểm tra chữ ký theo cách "self verification" của PayPal: RSA trên mã lần gửi, giờ gửi, Webhook ID và
// CRC32 của nội dung. CRC32 giả được: ai có một webhook thật của kênh này có thể sửa nội dung mà chữ ký vẫn
// đúng. Vì vậy nội dung chỉ dùng để biết phải hỏi lại khoản nào.
func (p *Provider) verify(ctx context.Context, cfg gateway.Config, r gateway.WebhookRequest) error {
	h := r.Header
	id, at, hook := h.Get("Paypal-Transmission-Id"), h.Get("Paypal-Transmission-Time"), cfg.Get("webhook_id")
	sent, terr := time.Parse(time.RFC3339, at)
	sig, serr := base64.StdEncoding.DecodeString(h.Get("Paypal-Transmission-Sig"))
	u, uerr := url.Parse(h.Get("Paypal-Cert-Url"))
	if terr != nil || serr != nil || uerr != nil || id == "" || hook == "" || len(sig) != 256 ||
		h.Get("Paypal-Auth-Algo") != "SHA256withRSA" || !certRE.MatchString(u.Path) {
		return gateway.ErrInvalidSignature
	}
	// Luôn tải từ địa chỉ API của kênh, không theo tên miền trong header.
	c, err := p.cert(ctx, cfg.Get("endpoint")+u.Path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%d", id, at, hook, crc32.ChecksumIEEE(r.Body)))
	if sent.Before(c.since) || sent.After(c.till) || rsa.VerifyPKCS1v15(c.key, crypto.SHA256, sum[:], sig) != nil {
		return gateway.ErrInvalidSignature
	}
	return nil
}

func (p *Provider) cert(ctx context.Context, from string) (cert, error) {
	p.mu.Lock()
	c, ok := p.certs[from]
	p.mu.Unlock()
	if ok {
		return c, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return cert{}, err
	}
	status, body, err := p.send(req)
	if err != nil {
		return cert{}, err
	}
	if status == http.StatusNotFound {
		return cert{}, gateway.ErrInvalidSignature
	}
	block, _ := pem.Decode(body)
	if status != http.StatusOK || block == nil {
		return cert{}, fmt.Errorf("không tải được chứng thư của PayPal: HTTP %d", status)
	}
	x, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return cert{}, err
	}
	key, ok := x.PublicKey.(*rsa.PublicKey)
	if !ok || key.Size() != 256 {
		return cert{}, errors.New("chứng thư của PayPal dùng loại khoá lạ")
	}
	c = cert{key, x.NotBefore, x.NotAfter}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.certs) >= maxCerts {
		clear(p.certs)
	}
	p.certs[from] = c
	return c, nil
}

// ParseWebhook: kết quả và số tiền luôn được hỏi lại PayPal (Unsigned), xem verify.
func (p *Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.Result{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.verify(ctx, cfg, r); err != nil {
		return gateway.Result{}, err
	}
	var e struct {
		Type     string `json:"event_type"`
		Resource struct {
			CustomID string `json:"custom_id"`
			Links    []link
			Units    []struct {
				CustomID string `json:"custom_id"`
			} `json:"purchase_units"`
			Disputed []struct {
				ID string `json:"seller_transaction_id"`
			} `json:"disputed_transactions"`
		}
	}
	if err := json.Unmarshal(r.Body, &e); err != nil {
		return gateway.Result{}, err
	}
	ref, txn := "", ""
	switch {
	case e.Type == "CHECKOUT.ORDER.APPROVED":
		if len(e.Resource.Units) == 1 {
			ref = e.Resource.Units[0].CustomID
		}
	case e.Type == "PAYMENT.CAPTURE.REFUNDED", e.Type == "PAYMENT.CAPTURE.REVERSED", strings.HasPrefix(e.Type, "PAYMENT.REFUND."):
		for _, l := range e.Resource.Links {
			if m := captureRE.FindStringSubmatch(l.Href); m != nil && l.Rel == "up" {
				txn = m[1]
			}
		}
	case strings.HasPrefix(e.Type, "PAYMENT.CAPTURE."):
		ref = e.Resource.CustomID
	case strings.HasPrefix(e.Type, "CUSTOMER.DISPUTE."):
		if len(e.Resource.Disputed) > 0 {
			txn = e.Resource.Disputed[0].ID
		}
	}
	switch {
	case ref != "":
		return gateway.Result{Ref: ref, Status: gateway.StatusPending, RawCode: e.Type, Unsigned: true}, nil
	case idRE.MatchString(txn):
		return gateway.Result{ProviderTxnID: txn, Reversal: true}, nil
	}
	return gateway.Result{}, gateway.ErrIgnored // tài khoản PayPal có thể dùng chung với hệ thống khác
}

// WebhookReply: mã ngoài 2xx khiến PayPal gửi lại tối đa 25 lần trong 3 ngày.
func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code := http.StatusOK
	switch o {
	case gateway.OutcomeError:
		code = http.StatusInternalServerError
	case gateway.OutcomeInvalidSignature, gateway.OutcomeBadRequest:
		code = http.StatusBadRequest
	}
	return gateway.Reply{Status: code, ContentType: "application/json", Body: fmt.Sprintf(`{"result":%q}`, o)}
}
