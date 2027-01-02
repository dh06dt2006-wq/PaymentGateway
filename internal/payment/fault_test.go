package payment

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// bench là một merchant thử gọi thẳng vào Service, không qua HTTP.
type bench struct {
	*testing.T
	ctx  context.Context
	db   *pgxpool.Pool
	s    *Service
	mock *mock.Provider
	id   int64
	me   Caller
}

const benchSecret = "khoa-thu-cua-kenh"

func newBench(t *testing.T) *bench {
	t.Helper()
	t.Parallel()
	b := &bench{T: t, ctx: store.System(t.Context()), db: testdb.New(t), mock: mock.New("http://x")}
	k, err := secret.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(make([]byte, 32)))
	b.must(err)
	b.s = New(b.db, gateway.NewRegistry(b.mock), secret.LocalBox(k), "http://x", slog.New(slog.DiscardHandler))
	b.id, b.me = b.shop("a")
	return b
}

func (b *bench) shop(code string) (int64, Caller) {
	b.Helper()
	id, err := b.s.CreateMerchant(b.ctx, audit.CLI, code, "Shop "+code, "")
	b.must(err)
	_, err = b.s.CreateChannel(b.ctx, audit.CLI, id, NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1000, MaxAmount: 1e9, Config: map[string]string{"secret": benchSecret}})
	b.must(err)
	key, err := b.s.CreateAPIKey(b.ctx, audit.CLI, id, NewAPIKey{Name: "thử", Bearer: true, Scopes: Scopes, DailyLimits: map[string]int64{"VND": 1e12}, RefundLimits: map[string]int64{"VND": 1e12}})
	b.must(err)
	c, err := b.s.Authenticate(b.ctx, Credentials{Bearer: key})
	b.must(err)
	return id, c
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sql(q string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.ctx, q, args...)
	b.must(err)
}

func (b *bench) val(q string, args ...any) (v string) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `SELECT (`+q+`)::text`, args...).Scan(&v))
	return v
}

// sweep làm hỏng lần lượt từng truy vấn của do. Lần cuối không hỏng gì thì phải xong.
func (b *bench) sweep(do func(ctx context.Context) error) {
	b.Helper()
	testdb.Retry(b, b.ctx, do)
}

// pay tạo một thanh toán trả thẳng và trả mã thanh toán, mã giao dịch.
func (b *bench) buy(req string, more ...func(*PaymentRequest)) (uid, ref string) {
	b.Helper()
	r := PaymentRequest{RequestID: req, AccountRef: "u1", Amount: 5000, Currency: "VND", Channel: "main", Flow: FlowDirect}
	for _, f := range more {
		f(&r)
	}
	p, _, err := b.s.CreatePayment(b.ctx, b.me, r)
	b.must(err)
	return p.UID, b.ref(p.UID)
}

func (b *bench) ref(uid string) string {
	b.Helper()
	return b.val(`SELECT t.ref FROM transactions t JOIN payments p ON p.id=t.payment_id WHERE p.uid=$1 ORDER BY t.id DESC LIMIT 1`, uid)
}

func (b *bench) hook(ctx context.Context, body []byte, h map[string][]string) error {
	return b.hookOn(ctx, b.s, body, h)
}

func (b *bench) hookOn(ctx context.Context, s *Service, body []byte, h map[string][]string) error {
	if r := s.HandleWebhook(ctx, b.val(`SELECT uid FROM channels WHERE merchant_id=$1 AND code='main'`, b.id), gateway.WebhookRequest{Header: h, Body: body}); r.Status != 200 {
		return errors.New(r.Body)
	}
	return nil
}

func (b *bench) pay(ref string) {
	b.Helper()
	body, h := mock.Sign(benchSecret, ref, gateway.StatusPaid, 5000, "VND")
	b.must(b.hook(b.ctx, body, h))
}

func (b *bench) card(account string) string {
	b.Helper()
	k, err := b.s.SetupCard(b.ctx, b.me, CardRequest{AccountRef: account, Channel: "main"})
	b.must(err)
	b.mock.SaveCard(k.UID, mock.CardOK)
	_, _, err = b.s.OnCardReturn(b.ctx, k.UID)
	b.must(err)
	return k.UID
}

// Mất database ở bất kỳ câu nào thì thao tác báo lỗi, không để lại gì dở dang, và làm lại thì xong.
func TestDatabaseFaults(t *testing.T) {
	b := newBench(t)
	s, by := b.s, audit.CLI
	now := time.Now()

	// Cấu hình.
	b.sweep(func(ctx context.Context) error { return s.SetMerchantEnabled(ctx, by, b.id, true) })
	n := 0
	b.sweep(func(ctx context.Context) error {
		n++
		_, err := s.CreateMerchant(ctx, by, "moi-"+string(rune('a'+n)), "Mới", "")
		return err
	})
	b.sweep(func(ctx context.Context) error {
		n++
		_, err := s.CreateChannel(ctx, by, b.id, NewChannel{Code: "k-" + string(rune('a'+n)), Provider: "mock", Currency: "VND", MinAmount: 1000, MaxAmount: 1e6, Config: map[string]string{"secret": "x"}})
		return err
	})
	b.sweep(func(ctx context.Context) error {
		return s.UpdateChannel(ctx, by, b.id, "main", ChannelUpdate{Name: "Chính", Enabled: true, MinAmount: 1000, MaxAmount: 1e9, Config: map[string]string{"secret": benchSecret}})
	})
	b.sweep(func(ctx context.Context) error {
		_, err := s.CreateAPIKey(ctx, by, b.id, NewAPIKey{Name: "k", Scopes: []string{ScopeRead}})
		return err
	})
	b.sweep(func(ctx context.Context) error {
		keys, err := s.ListAPIKeys(ctx, b.id)
		if err != nil {
			return err
		}
		return already(CodeNotFound, s.RevokeAPIKey(ctx, by, b.id, keys[0].ID))
	})
	b.sweep(func(ctx context.Context) error {
		return s.SetReturnOrigins(ctx, by, b.id, []string{"https://shop.example"})
	})
	b.sweep(func(ctx context.Context) error { return s.SetEmbed(ctx, by, b.id, true) })
	b.sweep(func(ctx context.Context) error { _, err := s.Integration(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error {
		return s.SetCreditRule(ctx, by, b.id, "VND", "xu", CreditConfig{PerAmount: 1000, Credits: 1})
	})
	b.sweep(func(ctx context.Context) error { _, err := s.CreditRules(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error { _, _, err := s.QuoteCredit(ctx, b.id, 5000, "VND"); return err })
	b.sweep(func(ctx context.Context) error { return s.SetRetention(ctx, by, b.id, 365) })
	b.sweep(func(ctx context.Context) error { _, err := s.RotateKeys(ctx, by, mustRing(t)); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.ReplaceMerchantKey(ctx, by, b.id); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.VerifySecrets(ctx, mustRing(t)); return err })

	// Website tự nối.
	b.sql(`INSERT INTO admin_users (email, password_hash) VALUES ('chu@example.com','x')`)
	b.sql(`INSERT INTO merchant_users (merchant_id, user_id, role) SELECT $1, id, 'admin' FROM admin_users`, b.id)
	owner := audit.Actor{UserID: 1, Name: "chu@example.com"}
	verifier := "0123456789012345678901234567890123456789abc"
	req := ConnectRequest{Site: "https://web.example", Name: "Web", Platform: "woocommerce", WebhookURL: "https://web.example/h", ReturnURL: "https://web.example/back",
		State: strings.Repeat("s", 32), Challenge: pkce(verifier), Scopes: PluginScopes}
	b.sweep(func(ctx context.Context) error {
		code, err := s.ApproveConnection(ctx, owner, b.id, req, nil)
		if err != nil {
			return err
		}
		_, err = s.Connect(ctx, code, verifier)
		return err
	})
	b.sweep(func(ctx context.Context) error {
		code, err := s.ApproveConnection(b.ctx, owner, b.id, req, nil)
		b.must(err)
		_, err = s.Connect(ctx, code, verifier)
		return err
	})
	b.sweep(func(ctx context.Context) error {
		list, err := s.Connections(ctx, b.id)
		if err != nil || len(list) == 0 {
			return err
		}
		return s.Disconnect(ctx, by, b.id, list[0].ID)
	})

	// Thanh toán: dù hỏng ở đâu, gửi lại cùng request_id chỉ ra một thanh toán.
	r := PaymentRequest{RequestID: "p1", AccountRef: "u1", Amount: 5000, Currency: "VND", Channel: "main", Flow: FlowDirect, Credit: &CreditRequest{}, ReturnURL: "https://shop.example/x"}
	var uid string
	b.sweep(func(ctx context.Context) error {
		p, _, err := s.CreatePayment(ctx, b.me, r)
		uid = p.UID
		return err
	})
	if n := b.val(`SELECT count(*) FROM payments WHERE request_id='p1'`); n != "1" {
		t.Error("gửi lại tạo", n, "thanh toán")
	}
	hosted := r
	hosted.RequestID, hosted.Flow, hosted.Channel = "p2", "", ""
	h, _, err := s.CreatePayment(b.ctx, b.me, hosted)
	b.must(err)
	b.sweep(func(ctx context.Context) error { _, err := s.Checkout(ctx, h.UID); return err })
	b.sweep(func(ctx context.Context) error {
		b.sql(`DELETE FROM transaction_events WHERE transaction_id IN (SELECT id FROM transactions WHERE payment_id=$1)`, h.ID)
		b.sql(`DELETE FROM transactions WHERE payment_id=$1`, h.ID)
		_, err := s.StartPayment(ctx, h.UID, "main", "1.2.3.4")
		return err
	})
	b.sweep(func(ctx context.Context) error { _, err := s.StartPayment(ctx, h.UID, "main", "1.2.3.4"); return err })
	ref := b.ref(uid)
	body, head := mock.Sign(benchSecret, ref, gateway.StatusPaid, 5000, "VND")
	b.sweep(func(ctx context.Context) error { return b.hook(ctx, body, head) })
	if got := b.val(`SELECT status||' '||(SELECT count(*) FROM outbox WHERE payload::text LIKE '%payment.paid%') FROM payments WHERE uid=$1`, uid); got != "paid 1" && got != "paid 0" {
		t.Error("trả tiền rồi phải đúng một lần", got)
	}
	b.sweep(func(ctx context.Context) error { _, err := s.OnReturn(ctx, ref); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.AckCredit(ctx, by, b.id, uid); return err })
	b.sweep(func(ctx context.Context) error {
		_, err := s.ListPayments(ctx, b.id, PaymentFilter{Limit: 10, After: uid})
		return err
	})
	b.sweep(func(ctx context.Context) error {
		_, err := s.ListTransactions(ctx, b.id, Filter{Limit: 10, After: ref})
		return err
	})
	b.sweep(func(ctx context.Context) error { _, err := s.PaymentAttention(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.Today(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error {
		_, err := s.Report(ctx, b.id, "day", now.Add(-24*time.Hour), now)
		return err
	})
	b.sweep(func(ctx context.Context) error {
		ch, err := s.GetChannel(ctx, b.id, "main")
		if err == nil {
			_, err = s.FindForRecon(ctx, ch.ID, []string{ref}, nil, now.Add(-time.Hour), now)
		}
		return err
	})
	b.sweep(func(ctx context.Context) error {
		p, err := s.GetPayment(ctx, b.id, uid)
		if err == nil {
			_, err = s.Attempts(ctx, p.ID)
		}
		return err
	})
	tx, err := s.GetTransaction(b.ctx, b.id, ref)
	b.must(err)
	b.sweep(func(ctx context.Context) error { _, err := s.TransactionDetail(ctx, tx); return err })

	// Trả trùng, lệch tiền, hết hạn, thất bại, tiến trình nền hỏi lại.
	dup, _, err := s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "dup", Amount: 5000, Currency: "VND"})
	b.must(err)
	_, err = s.StartPayment(b.ctx, dup.UID, "main", "")
	b.must(err)
	first := b.ref(dup.UID)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, currency, status, expires_at) SELECT merchant_id, channel_id, payment_id, 'LANHAI', 'lan-hai', account_ref, amount, currency, status, expires_at FROM transactions WHERE ref=$1`, first)
	b.pay(first)
	again, head2 := mock.Sign(benchSecret, "LANHAI", gateway.StatusPaid, 5000, "VND")
	b.sweep(func(ctx context.Context) error { return b.hook(ctx, again, head2) })
	b.sweep(func(ctx context.Context) error { _, err := s.ResolveDuplicate(ctx, by, b.id, dup.UID); return err })
	_, failed := b.buy("fail")
	fb, fh := mock.Sign(benchSecret, failed, gateway.StatusFailed, 5000, "VND")
	b.sweep(func(ctx context.Context) error { return b.hook(ctx, fb, fh) })
	for _, approve := range []bool{true, false} {
		_, odd := b.buy("lech" + map[bool]string{true: "1", false: "2"}[approve])
		ob, oh := mock.Sign(benchSecret, odd, gateway.StatusPaid, 4000, "VND")
		b.sweep(func(ctx context.Context) error { return b.hook(ctx, ob, oh) })
		b.sweep(func(ctx context.Context) error {
			return already(CodeInvalid, s.ResolveReview(ctx, by, b.id, odd, approve, "xem rồi"))
		})
	}
	_, slow := b.buy("slow")
	b.sweep(func(ctx context.Context) error { _, err := s.SyncNow(ctx, by, b.id, slow); return err })
	poll := func(ctx context.Context) error {
		b.sql(`UPDATE transactions SET created_at=now()-interval '2 days', expires_at=now()-interval '2 days', last_checked_at=NULL, status='pending' WHERE ref=$1`, slow)
		_, err := s.PollPending(ctx, DefaultPollPolicy)
		return err
	}
	b.sweep(poll)
	b.buy("old")
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE payments SET expires_at=now()-interval '1 day' WHERE request_id='old'`)
		b.sql(`UPDATE transactions SET status='expired' WHERE payment_id=(SELECT id FROM payments WHERE request_id='old')`)
		_, err := s.ExpirePayments(ctx)
		return err
	})

	// Hoàn tiền: hỏng ở đâu cũng chỉ gửi cổng một lần.
	b.sweep(func(ctx context.Context) error { _, err := s.Refundable(ctx, tx); return err })
	b.sweep(func(ctx context.Context) error {
		_, _, err := s.CreateRefund(ctx, b.me, uid, GatewayRefundRequest{RequestID: "f1", Amount: 1000, Reason: "x"})
		return err
	})
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE refunds SET next_check_at=now(), status='pending' WHERE request_id='f1'`)
		_, err := s.RunRefunds(ctx)
		return err
	})
	if got := b.val(`SELECT status||' '||(SELECT sum(amount)::text FROM refunds) FROM refunds WHERE request_id='f1'`); got != "succeeded 1000" {
		t.Error("hoàn đúng một lần", got)
	}
	b.sweep(func(ctx context.Context) error { _, err := s.ListRefunds(ctx, b.id, uid); return err })
	b.mock.SetRefund(mock.RefundPending)
	f, _, err := s.CreateRefund(b.ctx, b.me, uid, GatewayRefundRequest{RequestID: "f2", Amount: 1000})
	b.must(err)
	b.sql(`UPDATE refunds SET sent_at=now()-interval '2 days' WHERE request_id='f2'`)
	b.sweep(func(ctx context.Context) error {
		_, err := s.CloseRefund(ctx, by, b.id, f.ID, true, "gọi hỏi cổng rồi")
		return already(CodeInvalid, err)
	})
	b.mock.SetRefund(mock.RefundOK)
	b.sweep(func(ctx context.Context) error {
		return s.RecordRefund(ctx, by, b.id, ref, "tay-1", 500, "hoàn ở trang cổng")
	})
	b.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, d *[]gateway.Dispute) {
		*r = append(*r, gateway.SeenRefund{ID: "NGOAI", Amount: 700, Status: gateway.StatusPending, RawCode: "x"})
		*d = append(*d, gateway.Dispute{ID: "KN1", Amount: 5000, Currency: "VND", Status: gateway.DisputeOpen, Reason: "fraud"})
	})
	b.sweep(func(ctx context.Context) error { _, _, err := s.SyncReversals(ctx, tx); return err })
	b.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, d *[]gateway.Dispute) {
		(*r)[len(*r)-1].Status, (*d)[0].Status = gateway.StatusPaid, gateway.DisputeLost
	})
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE refunds SET next_check_at=now() WHERE status='pending'`)
		_, err := s.RunRefunds(ctx)
		return err
	})
	b.sweep(func(ctx context.Context) error { _, _, err := s.SyncReversals(ctx, tx); return err })
	rb, rh := mock.SignReversal(benchSecret, ref)
	b.sweep(func(ctx context.Context) error { return b.hook(ctx, rb, rh) })

	// Thẻ và lịch trừ.
	b.sweep(func(ctx context.Context) error {
		_, err := s.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
		return err
	})
	k, err := s.SetupCard(b.ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.must(err)
	b.mock.SaveCard(k.UID, mock.CardOK)
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE cards SET updated_at=created_at WHERE status='pending'`) // không thì năm giây sau mới hỏi lại cổng
		_, _, err := s.OnCardReturn(ctx, k.UID)
		return err
	})
	b.sweep(func(ctx context.Context) error { _, err := s.ListCards(ctx, b.id, "u1"); return err })
	charge := PaymentRequest{RequestID: "the", AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: k.UID}
	b.sweep(func(ctx context.Context) error { _, _, err := s.CreatePayment(ctx, b.me, charge); return err })
	if n := b.val(`SELECT count(*) FROM transactions t JOIN payments p ON p.id=t.payment_id WHERE p.request_id='the'`); n != "1" {
		t.Error("trừ thẻ", n, "lần")
	}
	auto := AutopayRequest{RequestID: "a1", AccountRef: "u1", CardID: k.UID, Type: TypeSchedule, Every: "month", Amount: 5000, Credit: true}
	var a Autopay
	b.sweep(func(ctx context.Context) error { a, _, err = s.CreateAutopay(ctx, by, b.me, auto); return err })
	for _, action := range []string{"pause", "resume"} {
		b.sweep(func(ctx context.Context) error { _, err := s.SetAutopay(ctx, by, b.id, a.UID, action); return err })
	}
	b.sweep(func(ctx context.Context) error { _, err := s.ListAutopays(ctx, b.id, "u1"); return err })
	run := func(ctx context.Context) error {
		b.sql(`UPDATE autopays SET next_run_at=now(), running=false, status='active' WHERE uid=$1`, a.UID)
		if _, err := s.RunAutopays(ctx); err != nil {
			return err
		}
		b.sql(`UPDATE autopays SET check_at=now() WHERE running`)
		_, err := s.RunAutopays(ctx)
		return err
	}
	b.sweep(run)
	b.sweep(func(ctx context.Context) error {
		return already(CodeNotFound, s.RemoveCard(ctx, by, b.id, k.UID))
	})
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE cards SET detach_at=now() WHERE uid=$1`, k.UID)
		_, err := s.RunAutopays(ctx)
		return err
	})

	// Link, gói, duyệt, báo lừa đảo.
	var l Link
	b.sweep(func(ctx context.Context) error {
		var err error
		l, err = s.CreateLink(ctx, by, b.id, NewLink{Title: "Áo", Amount: 5000, Currency: "VND", AccountRef: "u1", Credit: true})
		return err
	})
	b.sweep(func(ctx context.Context) error { return s.SetLinkEnabled(ctx, by, b.id, l.UID, true) })
	b.sweep(func(ctx context.Context) error { _, err := s.ListLinks(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.OpenLink(ctx, l.UID, 0, ""); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.Setup(ctx, b.id); return err })
	b.sql(`UPDATE merchants SET approved_at=NULL WHERE id=$1`, b.id)
	b.sql(`INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ('vanhanh@example.com','x',true)`)
	b.sql(`INSERT INTO abuse_reports (merchant_id, payment_id, reporter) SELECT merchant_id, id, uid::bytea FROM payments WHERE request_id IN ('old','slow')`)
	b.sweep(func(ctx context.Context) error { return s.ReportAbuse(ctx, h.UID, "1.2.3.4", "lừa") })
	if got := b.val(`SELECT enabled FROM merchants WHERE id=$1`, b.id); got != "false" {
		t.Error("ba người báo thì phải khoá")
	}
	b.must(s.SetMerchantEnabled(b.ctx, by, b.id, true))
	b.sweep(func(ctx context.Context) error { _, err := s.AbuseReports(ctx, b.id); return err })
	b.sweep(func(ctx context.Context) error {
		return s.RequestReview(ctx, by, b.id, "Bán áo thun in theo yêu cầu")
	})
	b.sweep(func(ctx context.Context) error { return s.Approve(ctx, by, b.id) })
	_, _ = b.shop("phi")
	s.UseBilling("phi")
	plan := Plan{Code: "pro", Name: "Pro", Price: 200000, Currency: "VND", Active: true}
	b.sweep(func(ctx context.Context) error { return s.SavePlan(ctx, by, plan) })
	b.sweep(func(ctx context.Context) error { _, err := s.Plans(ctx); return err })
	b.sweep(func(ctx context.Context) error { _, err := s.PlansForSale(ctx); return err })
	b.sweep(func(ctx context.Context) error { return s.SetPlan(ctx, by, b.id, "pro", nil) })
	b.sweep(func(ctx context.Context) error { _, err := s.Shop(ctx, b.id); return err })
	buyPlan := func(ctx context.Context) error {
		b.sql(`UPDATE invoices SET created_at=now()-interval '1 day'`)
		return s.BuyPlan(ctx, by, b.id, "pro", 1, "https://admin.example/x")
	}
	b.sweep(buyPlan)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, paid_amount, currency, status, expires_at, paid_at) SELECT p.merchant_id, c.id, p.id, 'PHI'||p.id, 'phi'||p.id, '', p.amount, p.amount, 'VND', 'paid', now(), now()
		FROM payments p JOIN invoices i ON i.payment_id=p.id JOIN channels c ON c.merchant_id=p.merchant_id`)
	b.sql(`UPDATE payments p SET status='paid', paid_at=now(), paid_transaction_id=t.id FROM transactions t WHERE t.payment_id=p.id AND t.ref LIKE 'PHI%'`)
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE invoices SET paid_at=NULL`)
		b.sql(`UPDATE merchants SET plan_until=now()+interval '1 day', plan_notice=0 WHERE id=$1`, b.id)
		return s.RunBilling(ctx)
	})
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE merchants SET plan_notice=0, plan_until=now()+interval '1 day' WHERE id=$1`, b.id)
		return s.RunBilling(ctx)
	})
	b.sweep(func(ctx context.Context) error { _, err := s.Invoices(ctx, b.id); return err })

	// Key ký, hạn mức của key và của gói, những việc làm lại nhiều lần.
	key, err := s.CreateAPIKey(b.ctx, by, b.id, NewAPIKey{Name: "ký", Scopes: []string{ScopeRead}})
	b.must(err)
	id, _, _ := strings.Cut(strings.TrimPrefix(key, "pgs_"), "_")
	nonce := 0
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE api_keys SET last_used_at=NULL`)
		nonce++
		cr := Credentials{KeyID: id, Timestamp: fmt.Sprint(time.Now().Unix()), Nonce: fmt.Sprintf("%020d", nonce), Method: "GET", URI: "/x"}
		cr.Signature = SignRequest(key, cr.Timestamp, cr.Nonce, cr.Method, cr.URI, nil)
		_, err := s.Authenticate(ctx, cr)
		return err
	})
	b.sql(`UPDATE plans SET monthly_payments=1000, daily_amount='{"VND":1000000000}' WHERE code='pro'`)
	b.must(s.SetPlan(b.ctx, by, b.id, "pro", nil))
	two := hosted
	two.RequestID = "p3"
	b.sweep(func(ctx context.Context) error { _, _, err := s.CreatePayment(ctx, b.me, two); return err })
	b.sweep(func(ctx context.Context) error { _, _, err := s.CreatePayment(ctx, b.me, two); return err })
	once, err := s.CreateLink(b.ctx, by, b.id, NewLink{Title: "Một lần", Amount: 5000, Currency: "VND", AccountRef: "u1", Once: true})
	b.must(err)
	b.sweep(func(ctx context.Context) error { _, err := s.OpenLink(ctx, once.UID, 0, ""); return err })
	back, bref := b.buy("hoan")
	b.pay(bref)
	b.sweep(func(ctx context.Context) error {
		_, err := s.AdminCreateRefund(ctx, by, b.id, back, GatewayRefundRequest{RequestID: "f9", Amount: 100, Reason: "x"})
		return err
	})
	// Duyệt khoản lệch tiền có credit: credit tính lại theo số thật nhận.
	lot, lref := b.buy("credit", func(r *PaymentRequest) { r.Credit = &CreditRequest{} })
	lb, lh := mock.Sign(benchSecret, lref, gateway.StatusPaid, 4000, "VND")
	b.must(b.hook(b.ctx, lb, lh))
	b.sweep(func(ctx context.Context) error {
		return already(CodeInvalid, s.ResolveReview(ctx, by, b.id, lref, true, "nhận"))
	})
	if got := b.val(`SELECT credit_amount FROM payments WHERE uid=$1`, lot); got != "4" {
		t.Error("credit theo số thật nhận", got)
	}
	// Đang chờ ở kênh này mà khách đổi sang kênh khác.
	b.sql(`UPDATE channels SET enabled=true WHERE code='k-a' OR code LIKE 'k-%'`)
	alt := b.val(`SELECT min(code) FROM channels WHERE code LIKE 'k-%' AND merchant_id=$1`, b.id)
	swap, _, err := s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "doi", Amount: 5000, Currency: "VND"})
	b.must(err)
	_, err = s.StartPayment(b.ctx, swap.UID, "main", "")
	b.must(err)
	b.sweep(func(ctx context.Context) error {
		b.sql(`DELETE FROM transactions WHERE payment_id=$1 AND channel_id<>(SELECT id FROM channels WHERE merchant_id=$2 AND code='main')`, swap.ID, b.id)
		_, err := s.StartPayment(ctx, swap.UID, alt, "")
		return err
	})
	b.sweep(func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
			_, _, err := OpenShop(ctx, tx, by, NewShop{Name: "Mới mở", Website: "https://moi.example"})
			return err
		})
	})

	// Dữ liệu khách, dọn dẹp, rời đi.
	settled := func() {
		b.sql(`UPDATE payments SET status='expired' WHERE status='pending'`)
		b.sql(`UPDATE transactions SET status='expired' WHERE status IN ('pending','review')`)
		b.sql(`UPDATE refunds SET status='failed', finished_at=now() WHERE status='pending'`)
		b.sql(`UPDATE disputes SET status='lost' WHERE status='open'`)
		b.sql(`UPDATE outbox SET delivered_at=now()`)
	}
	b.buy("u7", func(r *PaymentRequest) { r.AccountRef = "u7" })
	settled()
	b.sweep(func(ctx context.Context) error {
		_, err := s.EraseCustomer(ctx, by, b.id, "u7")
		return already(CodeNotFound, err)
	})
	b.sweep(func(ctx context.Context) error { _, err := s.ExportCustomer(ctx, by, b.id, "u1"); return err })
	b.sweep(func(ctx context.Context) error {
		_, err := s.EraseCustomer(ctx, by, b.id, "u1")
		return already(CodeNotFound, err)
	})
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE payments SET created_at=now()-interval '800 days', anonymized_at=NULL WHERE merchant_id=$1`, b.id)
		_, err := s.Anonymize(ctx)
		return err
	})
	b.sweep(func(ctx context.Context) error { return s.Clean(ctx) })
	b.sweep(func(ctx context.Context) error { return s.RemoveCreditRule(ctx, by, b.id, "VND") })
	b.sweep(func(ctx context.Context) error { return s.Export(ctx, by, b.id, io.Discard, func() {}) })
	b.sweep(func(ctx context.Context) error { _, err := s.Closing(ctx, b.id); return err })
	b.card("u9")
	for _, last := range []bool{false, true} {
		b.sweep(func(ctx context.Context) error {
			b.sql(`UPDATE merchants SET closing_at=NULL WHERE id=$1`, b.id)
			return s.Close(ctx, by, b.id, "a")
		})
		if !last {
			b.sweep(func(ctx context.Context) error {
				return already(CodeInvalid, s.CancelClose(ctx, by, b.id))
			})
		}
	}
	b.sql(`UPDATE payments SET status='pending', expires_at=now()+interval '1 hour' WHERE request_id='old'`)
	for range 2 { // lượt đầu gỡ thẻ, lượt sau chỉ còn khoản chờ trả
		b.sweep(func(ctx context.Context) error {
			b.sql(`UPDATE merchants SET closing_at=now(), close_warned=false WHERE id=$1`, b.id)
			return s.RunClosing(ctx)
		})
	}
	settled()
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE cards SET detach_at=NULL`) // lỗi lúc gỡ ở cổng thì worker làm lại sau một giờ
		return s.RunClosing(ctx)
	})
	if got := b.val(`SELECT closed_at IS NOT NULL FROM merchants WHERE id=$1`, b.id); got != "true" {
		t.Error("chưa đóng xong")
	}
}

func mustRing(t *testing.T) *secret.Keyring {
	t.Helper()
	k, err := secret.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pkce(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// already: lần trước đã làm xong, chỉ hỏng lúc đọc lại kết quả. Làm lại thì app báo việc đã xong bằng mã này.
func already(code string, err error) error {
	if IsCode(err, code) {
		return nil
	}
	return err
}
