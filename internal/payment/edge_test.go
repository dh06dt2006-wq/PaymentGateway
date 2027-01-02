package payment

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

// plain là cổng chỉ biết thu tiền: không lưu thẻ, không hoàn, không cho hỏi khiếu nại.
type plain struct{ gateway.Provider }

// odd là cổng trả lời sai theo ý bài thử.
type odd struct {
	*mock.Provider
	setup  func() error
	result func(gateway.CardResult) (gateway.CardResult, error)
	remove error
	create error
	charge func(gateway.Result) gateway.Result
	query  func(gateway.Result) gateway.Result
	refund func() (gateway.RefundResult, error)
	parse  error
	parsed *gateway.Result
}

func (o *odd) SetupCard(ctx context.Context, cfg gateway.Config, r gateway.CardSetup) (gateway.CardSession, error) {
	if o.setup != nil {
		return gateway.CardSession{}, o.setup()
	}
	return o.Provider.SetupCard(ctx, cfg, r)
}

func (o *odd) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if o.create != nil {
		return gateway.Payment{}, o.create
	}
	return o.Provider.CreatePayment(ctx, cfg, r)
}

func (o *odd) CardResult(ctx context.Context, cfg gateway.Config, id string) (gateway.CardResult, error) {
	r, err := o.Provider.CardResult(ctx, cfg, id)
	if o.result != nil {
		return o.result(r)
	}
	return r, err
}

func (o *odd) RemoveCard(ctx context.Context, cfg gateway.Config, c gateway.Card) error {
	return errors.Join(o.remove, o.Provider.RemoveCard(ctx, cfg, c))
}

func (o *odd) ChargeCard(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest, c gateway.Card) (string, gateway.Result, error) {
	id, res, err := o.Provider.ChargeCard(ctx, cfg, r, c)
	if o.charge != nil {
		res = o.charge(res)
	}
	return id, res, err
}

func (o *odd) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	r, err := o.Provider.Query(ctx, cfg, q)
	if o.query != nil {
		r = o.query(r)
	}
	return r, err
}

func (o *odd) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if o.refund != nil {
		return o.refund()
	}
	return o.Provider.Refund(ctx, cfg, r)
}

func (o *odd) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	if o.parse != nil {
		return gateway.Result{}, o.parse
	}
	if o.parsed != nil {
		return *o.parsed, nil
	}
	return o.Provider.ParseWebhook(cfg, r)
}

// with là cùng hệ thống nhưng chạy với cổng khác.
func (b *bench) with(ps ...gateway.Provider) *Service {
	return New(b.db, gateway.NewRegistry(ps...), secret.LocalBox(mustRing(b.T)), "http://x", slog.New(slog.DiscardHandler))
}

func (b *bench) refused(err error, code, want string) {
	b.Helper()
	if !IsCode(err, code) || !strings.Contains(err.Error(), want) {
		b.Errorf("muốn %s %q, được %v", code, want, err)
	}
}

// race giữ kết quả của lock chưa ghi hẳn, chạy do cho tới khi nó phải chờ, rồi mới ghi: do thấy thay đổi vào đúng lúc đang chạy.
func (b *bench) race(lock func(tx pgx.Tx), do func()) {
	b.Helper()
	tx, err := b.db.Begin(b.ctx)
	b.must(err)
	defer tx.Rollback(b.ctx)
	lock(tx)
	done := make(chan struct{})
	go func() { do(); close(done) }()
	for b.val(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == "0" {
		select {
		case <-done:
			b.Fatal("không phải chờ khoá nào")
		case <-time.After(2 * time.Millisecond):
		}
	}
	b.must(tx.Commit(b.ctx))
	<-done
}

func exec(b *bench, tx pgx.Tx, q string, args ...any) {
	b.Helper()
	_, err := tx.Exec(b.ctx, q, args...)
	b.must(err)
}

func TestRefusedInput(t *testing.T) {
	b := newBench(t)
	s, by, ctx := b.s, audit.CLI, b.ctx
	long := strings.Repeat("x", 300)
	card := b.card("u1")

	keyErr := func(n NewAPIKey) error { _, err := s.CreateAPIKey(ctx, by, b.id, n); return err }
	b.refused(keyErr(NewAPIKey{Name: "k", Scopes: Scopes, DailyLimits: map[string]int64{"VN": 1}}), CodeInvalid, "hạn mức mỗi ngày không hợp lệ")
	b.refused(keyErr(NewAPIKey{Name: "k", Scopes: []string{ScopeRead}, ValidFor: -1}), CodeInvalid, "hạn dùng")

	auto := func(f func(*AutopayRequest)) error {
		r := AutopayRequest{RequestID: "a1", AccountRef: "u1", CardID: card, Type: TypeSchedule, Every: "month", Amount: 5000}
		f(&r)
		_, _, err := s.CreateAutopay(ctx, by, b.me, r)
		return err
	}
	b.refused(auto(func(r *AutopayRequest) { r.RequestID = long }), CodeInvalid, "request_id quá 100 ký tự")
	b.refused(auto(func(r *AutopayRequest) { r.AccountRef = "u2" }), CodeNotFound, "không có thẻ")
	b.must(auto(func(*AutopayRequest) {}))
	b.refused(auto(func(r *AutopayRequest) { r.Amount = 6000 }), CodeConflict, "request_id đã dùng")
	uid := b.val(`SELECT uid FROM autopays`)
	_, err := s.SetAutopay(ctx, by, b.id, uid, "la")
	b.refused(err, CodeInvalid, "thao tác")
	_, err = s.SetAutopay(ctx, by, b.id, uid, "cancel")
	b.must(err)
	_, err = s.SetAutopay(ctx, by, b.id, uid, "resume")
	b.refused(err, CodeInvalid, "đã huỷ")

	_, err = s.SetupCard(ctx, b.me, CardRequest{Channel: "main"})
	b.refused(err, CodeInvalid, "thiếu account_ref")
	_, err = s.SetupCard(ctx, b.me, CardRequest{AccountRef: "u", Channel: "main", ReturnURL: "https://la.example/"})
	b.refused(err, CodeInvalid, "")

	_, err = s.CreateMerchant(ctx, by, "a", "Trùng", "")
	b.refused(err, CodeInvalid, "đã tồn tại")
	channel := func(f func(*NewChannel)) error {
		n := NewChannel{Code: "moi", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 10, Config: map[string]string{"secret": "x"}}
		f(&n)
		_, err := s.CreateChannel(ctx, by, b.id, n)
		return err
	}
	b.refused(channel(func(n *NewChannel) { n.Provider = "la" }), CodeInvalid, "không hỗ trợ cổng")
	b.refused(channel(func(n *NewChannel) { n.Code = "Có Dấu" }), CodeInvalid, "mã kênh chỉ gồm")
	b.refused(channel(func(n *NewChannel) { n.Currency = "XXX" }), CodeInvalid, "không hỗ trợ tiền tệ")
	b.refused(channel(func(n *NewChannel) { n.MaxAmount = 0 }), CodeInvalid, "hạn mức không hợp lệ")
	b.refused(channel(func(n *NewChannel) { n.Code = "main" }), CodeInvalid, "đã tồn tại")
	update := func(code string, f func(*ChannelUpdate)) error {
		u := ChannelUpdate{Name: "main", Enabled: true, MinAmount: 1000, MaxAmount: 1e9}
		f(&u)
		return s.UpdateChannel(ctx, by, b.id, code, u)
	}
	b.refused(update("main", func(u *ChannelUpdate) { u.MinAmount = 0 }), CodeInvalid, "hạn mức")
	b.refused(update("main", func(u *ChannelUpdate) { u.Name = " " }), CodeInvalid, "tên hiển thị")
	b.refused(update("la", func(*ChannelUpdate) {}), CodeNotFound, "không có kênh")
	b.refused(update("main", func(u *ChannelUpdate) { u.Config = map[string]string{"la": "1"} }), CodeInvalid, "la")
	b.must(update("main", func(u *ChannelUpdate) { u.Name = b.val(`SELECT name FROM channels WHERE code='main'`) }))
	if n := b.val(`SELECT count(*) FROM audit_logs WHERE action='channel.update'`); n != "0" {
		t.Error("không đổi gì thì không ghi nhật ký", n)
	}

	req := ConnectRequest{Site: "https://web.example", WebhookURL: "https://web.example/h", ReturnURL: "https://web.example/back", State: strings.Repeat("s", 32), Challenge: pkce("x"), Scopes: PluginScopes}
	approve := func(limits map[string]int64, f func(*ConnectRequest)) error {
		r := req
		f(&r)
		_, err := s.ApproveConnection(ctx, by, b.id, r, limits)
		return err
	}
	b.refused(approve(nil, func(r *ConnectRequest) { r.Name = long }), CodeInvalid, "name quá 100 ký tự")
	b.refused(approve(map[string]int64{"VND": 1}, func(*ConnectRequest) {}), CodeInvalid, "không xin quyền hoàn tiền")
	b.refused(approve(map[string]int64{"VND": -1}, func(r *ConnectRequest) { r.Scopes = append(slices.Clone(r.Scopes), ScopeRefund) }), CodeInvalid, "hạn mức")
	b.sql(`UPDATE merchants SET return_origins=(SELECT array_agg('https://s'||i||'.example') FROM generate_series(1,$1::int) i) WHERE id=$2`, maxOrigins, b.id)
	b.refused(approve(nil, func(*ConnectRequest) {}), CodeInvalid, "đã khai đủ")
	b.refused(s.SetReturnOrigins(ctx, by, b.id, strings.Fields(b.val(`SELECT string_agg('https://s'||i||'.example',' ') FROM generate_series(0,$1::int) i`, maxOrigins))), CodeInvalid, "tối đa")
	b.sql(`UPDATE merchants SET return_origins='{}' WHERE id=$1`, b.id)

	rule := func(currency, unit string, c CreditConfig) error {
		return s.SetCreditRule(ctx, by, b.id, currency, unit, c)
	}
	one := CreditConfig{PerAmount: 1000, Credits: 1}
	b.refused(rule("VND", "", one), CodeInvalid, "tên đơn vị credit")
	b.refused(rule("VN", "xu", one), CodeInvalid, "tiền tệ")
	b.refused(rule("VND", "xu", CreditConfig{}), CodeInvalid, "tỉ lệ")
	b.refused(rule("VND", "xu", CreditConfig{Packages: make([]CreditPackage, 51)}), CodeInvalid, "tối đa 50")
	b.must(rule("VND", "xu", one))
	quote := func(amount int64) error { _, _, err := s.QuoteCredit(ctx, b.id, amount, "VND"); return err }
	b.refused(quote(0), CodeInvalid, "số nguyên dương")
	b.refused(quote(1), CodeInvalid, "không đổi được credit")
	_, err = CreditConfig{PerAmount: 1, Credits: 1, Bonuses: []CreditBonus{{MinAmount: 1, Percent: 100}}}.Compute(maxAmount)
	b.refused(err, CodeInvalid, "quá lớn")

	link := func(n NewLink) error {
		n.Title, n.Currency = "x", "VND"
		_, err := s.CreateLink(ctx, by, b.id, n)
		return err
	}
	b.refused(link(NewLink{Amount: -1}), CodeInvalid, "số tiền")
	b.refused(link(NewLink{Amount: 1, AccountRef: "a", RefLabel: "b"}), CodeInvalid, "chỉ chọn một")
	b.refused(link(NewLink{Amount: 1, ValidFor: -1}), CodeInvalid, "hạn dùng")

	_, err = s.CloseRefund(ctx, by, b.id, "x", true, "")
	b.refused(err, CodeInvalid, "lý do")
	p, _ := b.buy("r1")
	_, err = s.AckCredit(ctx, by, b.id, p)
	b.refused(err, CodeInvalid, "chưa trả tiền")
	_, err = s.ResolveDuplicate(ctx, by, b.id, p)
	b.refused(err, CodeInvalid, "không bị trả trùng")
	b.pay(b.ref(p))
	_, err = s.SyncNow(ctx, by, b.id, b.ref(p))
	if b.val(`SELECT status FROM transactions WHERE ref=$1`, b.ref(p)); err != nil {
		b.refused(err, CodeInvalid, "đã chốt")
	}
	if code := shopCode(strings.Repeat("Cửa hàng ", 9)); len(code) > 40 {
		t.Error(code)
	}
	err = pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
		_, _, err := OpenShop(ctx, tx, by, NewShop{Name: "x", Website: "ftp://x"})
		return err
	})
	if err == nil {
		t.Error("website lạ phải bị từ chối")
	}
	// Chữ ký: dấu thời gian không phải số, và khoá ký không giải mã được.
	b.refused(s.checkSignature(ctx, b.me, "", Credentials{Timestamp: "hôm nay"}), CodeUnauthorized, "X-Timestamp")
	if err := s.checkSignature(ctx, b.me, "hỏng", Credentials{Timestamp: "1", Nonce: strings.Repeat("n", 20)}); err == nil || IsCode(err, CodeUnauthorized) {
		t.Error("khoá của app hỏng thì là lỗi của app, không phải của bên gọi", err)
	}
}

// Kênh và thẻ đổi trạng thái giữa lúc thanh toán đã tạo mà chưa gọi cổng.
func TestChangedBeforeCharge(t *testing.T) {
	b := newBench(t)
	card := b.card("u1")
	other := b.card("u2")
	charge := func(req string, c string) (Payment, error) {
		p, _, err := b.s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: req, AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: c})
		return p, err
	}
	_, err := charge("x", other)
	b.refused(err, CodeNotFound, "không có thẻ")
	_, _, err = b.s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "x", AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: card, Channel: "khac"})
	b.refused(err, CodeInvalid, "thuộc kênh main")

	b.sql(`ALTER TABLE transaction_events DISABLE TRIGGER USER`) // bảng này chỉ cho ghi thêm
	// replay đưa thanh toán về lúc máy dừng trước khi gọi cổng rồi gửi lại y hệt.
	replay := func(name, change, undo, reason string) {
		t.Helper()
		_, err := charge(name, card)
		b.must(err)
		b.sql(`UPDATE payments SET status='pending', paid_transaction_id=NULL, paid_at=NULL WHERE request_id=$1`, name)
		b.sql(`DELETE FROM outbox WHERE transaction_id IN (SELECT t.id FROM transactions t JOIN payments p ON p.id=t.payment_id WHERE p.request_id=$1)`, name)
		b.sql(`DELETE FROM transaction_events WHERE transaction_id IN (SELECT t.id FROM transactions t JOIN payments p ON p.id=t.payment_id WHERE p.request_id=$1)`, name)
		b.sql(`DELETE FROM transactions WHERE payment_id=(SELECT id FROM payments WHERE request_id=$1)`, name)
		b.sql(change)
		charges := b.mock.Charges
		p, err := charge(name, card)
		b.must(err)
		if p.Status != "failed" || p.FailureReason != reason || b.mock.Charges != charges {
			t.Errorf("%s: %s %s, trừ thẻ thêm %d lần", name, p.Status, p.FailureReason, b.mock.Charges-charges)
		}
		b.sql(undo)
	}
	replay("tắt kênh", `UPDATE channels SET enabled=false`, `UPDATE channels SET enabled=true`, CodeDisabled)
	replay("đổi mức", `UPDATE channels SET min_amount=10000`, `UPDATE channels SET min_amount=1000`, CodeOutOfRange)
	replay("gỡ thẻ", `UPDATE cards SET status='removed'`, `UPDATE cards SET status='active'`, CodeInvalid)
	if b.val(`SELECT count(*) FROM outbox WHERE payload::text LIKE '%payment.failed%'`) != "3" && b.val(`SELECT count(*) FROM outbox`) != "0" {
		t.Error("phải báo merchant")
	}
	// Key cũ chưa có hạn mức: không bị chặn.
	b.sql(`UPDATE api_keys SET daily_limits=NULL`)
	if p, err := charge("key cũ", card); err != nil || p.Status != "paid" {
		t.Error(p.Status, err)
	}
	h, _, err := b.s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "h", Amount: 5000, Currency: "VND"})
	b.must(err)
	b.sql(`UPDATE channels SET enabled=false`)
	if c, err := b.s.Checkout(b.ctx, h.UID); err != nil || len(c.Channels) != 0 {
		t.Error("trang vẫn phải hiện dù không còn cách trả", err)
	}
	_, err = b.s.SetupCard(b.ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.refused(err, CodeDisabled, "đang tắt")
	b.sql(`UPDATE channels SET enabled=true`)
	// Chưa kịp có link của cổng thì chưa có gì để hiện.
	d, dref := b.buy("direct")
	b.sql(`UPDATE transactions SET pay_url='' WHERE ref=$1`, dref)
	if p, err := b.s.GetPayment(b.ctx, b.id, d); err != nil || p.Next != nil {
		t.Error(p, err)
	}
	// Một thanh toán thử hai lần với nội dung khác nhau: không được lẫn.
	at := attempt{RequestID: attemptPrefix + "x", Channel: "main", Amount: 5000, paymentID: h.ID}
	_, _, err = b.s.createTx(b.ctx, b.id, at)
	b.must(err)
	at.Amount = 6000
	_, _, err = b.s.createTx(b.ctx, b.id, at)
	b.refused(err, CodeConflict, "request_id đã dùng")
	b.sql(`UPDATE merchants SET closing_at=now()+interval '1 day'`)
	b.sql(`INSERT INTO plans (code, name, price, currency, active) VALUES ('pro','Pro',1000,'VND',true)`)
	b.s.UseBilling("phi")
	b.refused(b.s.BuyPlan(b.ctx, audit.CLI, b.id, "pro", 1, ""), CodeInvalid, "đang đóng")
	b.sql(`UPDATE merchants SET closing_at=NULL`)
	// Số không kênh nào nhận: nói cả hai mức.
	_, err = b.s.CreateChannel(b.ctx, audit.CLI, b.id, NewChannel{Code: "lon", Provider: "mock", Currency: "VND", MinAmount: 10000, MaxAmount: 20000, Config: map[string]string{"secret": "x"}})
	b.must(err)
	b.sql(`UPDATE channels SET max_amount=6000 WHERE code='main'`)
	_, _, err = b.s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "giua", Amount: 8000, Currency: "VND"})
	b.refused(err, CodeOutOfRange, "tối đa 6.000 VND hoặc tối thiểu 10.000 VND")
}

// Cổng bị tháo khỏi máy chủ, hoặc không có tính năng mà trước đó từng dùng.
func TestProviderGone(t *testing.T) {
	b := newBench(t)
	card := b.card("u1")
	uid, ref := b.buy("p1")
	b.pay(ref)
	tx, err := b.s.GetTransaction(b.ctx, b.id, ref)
	b.must(err)
	f, _, err := b.s.CreateRefund(b.ctx, b.me, uid, GatewayRefundRequest{RequestID: "f1", Amount: 1000})
	b.must(err)
	none, bare := b.with(), b.with(plain{b.mock})
	ctx, by := b.ctx, audit.CLI

	ch, err := b.s.GetChannel(ctx, b.id, "main")
	b.must(err)
	if r := none.HandleWebhook(ctx, ch.UID, gateway.WebhookRequest{}); r.Status != 500 {
		t.Error("cổng thử lại sau", r.Status)
	}
	if _, err := none.QueryProvider(ctx, tx); err == nil {
		t.Error("phải báo lỗi")
	}
	if _, _, err := none.SyncReversals(ctx, tx); err == nil {
		t.Error("phải báo lỗi")
	}
	if _, err := none.Refundable(ctx, tx); err == nil {
		t.Error("phải báo lỗi")
	}
	b.refused(none.UpdateChannel(ctx, by, b.id, "main", ChannelUpdate{Name: "x", MinAmount: 1, MaxAmount: 2}), CodeInvalid, "không được bật trên máy chủ")
	if _, err := none.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"}); err == nil {
		t.Error("phải báo lỗi")
	}
	_, _, err = none.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "p2", Amount: 5000, Currency: "VND"})
	b.refused(err, CodeDisabled, "chưa có kênh")

	_, err = bare.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.refused(err, CodeInvalid, "không hỗ trợ lưu thẻ")
	r, err := bare.Refundable(ctx, tx)
	if err != nil || !strings.Contains(r.Blocked, "không có API hoàn tiền") {
		t.Error(r, err)
	}
	p, _, err := bare.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "p3", AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: card})
	if err != nil || p.Status != "failed" {
		t.Error("không trừ được thẻ thì phải hỏng hẳn", p.Status, err)
	}
	if _, ok, err := bare.SyncReversals(ctx, tx); ok || err != nil {
		t.Error(ok, err)
	}
	b.must(bare.sync(ctx, tx, "manual"))
	body, h := mock.SignReversal(benchSecret, ref)
	if r := bare.HandleWebhook(ctx, ch.UID, gateway.WebhookRequest{Header: h, Body: body}); r.Status != 200 {
		t.Error(r)
	}
	for _, s := range []*Service{none, bare} { // lần hoàn đang chờ: giữ nguyên, không đoán kết quả
		b.sql(`UPDATE refunds SET status='pending', finished_at=NULL, next_check_at=now() WHERE ref=$1`, f.ID)
		if _, err := s.RunRefunds(ctx); err != nil {
			t.Error(err)
		}
		if st := b.val(`SELECT status FROM refunds WHERE ref=$1`, f.ID); st != "pending" {
			t.Error(st)
		}
	}
	two := b.with(b.mock, renamed{b.mock})
	if got := two.Providers(); len(got) != 2 || got[0].Name != "A" {
		t.Error("xếp theo tên", got)
	}
	// Hai cổng cùng có thì cấu hình thường (không bí mật) đổi cũng phải ghi nhật ký.
	_, err = two.CreateChannel(ctx, by, b.id, NewChannel{Code: "a", Provider: "a", Currency: "VND", MinAmount: 1, MaxAmount: 2, Config: map[string]string{"secret": "x", "ma": "1"}})
	b.must(err)
	b.must(two.UpdateChannel(ctx, by, b.id, "a", ChannelUpdate{Name: "a", Enabled: true, MinAmount: 1, MaxAmount: 2, Config: map[string]string{"ma": "2"}}))
	if d := b.val(`SELECT detail FROM audit_logs WHERE action='channel.update' ORDER BY id DESC LIMIT 1`); !strings.Contains(d, "ma: 1 → 2") {
		t.Error(d)
	}
}

type renamed struct{ gateway.Provider }

func (r renamed) Info() gateway.Info {
	i := r.Provider.Info()
	i.Code, i.Name = "a", "A"
	i.Fields = append(slices.Clone(i.Fields), gateway.Field{Key: "ma", Label: "Mã"})
	return i
}

// Cổng trả lời sai, trả lời lạ hoặc không trả lời.
func TestProviderMisbehaves(t *testing.T) {
	b := newBench(t)
	o := &odd{Provider: b.mock}
	s := b.with(o)
	ctx, by := b.ctx, audit.CLI
	card := b.card("u1")
	ch, err := s.GetChannel(ctx, b.id, "main")
	b.must(err)

	o.setup = func() error { return errors.New("sập") }
	_, err = s.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.refused(err, CodeProvider, "không phản hồi")
	o.setup = nil

	k, err := s.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.must(err)
	session := b.val(`SELECT session_id FROM cards WHERE uid=$1`, k.UID)
	for _, r := range []struct {
		res gateway.CardResult
		err error
	}{{err: errors.New("sập")}, {res: gateway.CardResult{Ref: "the-khac", Status: gateway.StatusPaid}}} {
		o.result = func(gateway.CardResult) (gateway.CardResult, error) { return r.res, r.err }
		if out, err := s.completeCard(ctx, ch.ID, k.UID, session); err == nil || out != gateway.OutcomeError {
			t.Error(out, err)
		}
	}
	if _, err := b.with().completeCard(ctx, ch.ID, k.UID, session); err == nil {
		t.Error("phải báo lỗi")
	}
	if out, err := s.completeCard(ctx, ch.ID, k.UID, "phien-khac"); err != nil || out != gateway.OutcomeNotFound {
		t.Error(out, err)
	}
	// Webhook báo lưu thẻ mà hỏi lại cổng thì hỏng: trả lỗi để cổng gửi lại.
	o.result = func(gateway.CardResult) (gateway.CardResult, error) { return gateway.CardResult{}, errors.New("sập") }
	o.parsed = &gateway.Result{Ref: k.UID, CardSession: session}
	if r := s.HandleWebhook(ctx, ch.UID, gateway.WebhookRequest{}); r.Status < 500 {
		t.Error(r)
	}
	// Cổng báo từng lần chuyển khoản: phải cộng dồn, và hỏng lúc cộng thì cổng gửi lại.
	_, many := b.buy("nhieu")
	o.parsed = &gateway.Result{Ref: many, SingleTransfer: true, Status: gateway.StatusPaid, Amount: 4000, Currency: "VND", ProviderTxnID: "T1"}
	b.sweep(func(ctx context.Context) error { return b.hookOn(ctx, s, nil, nil) })
	o.parsed = nil
	o.result = func(gateway.CardResult) (gateway.CardResult, error) {
		return gateway.CardResult{Ref: k.UID, Status: gateway.StatusFailed}, nil
	}
	if _, err := s.completeCard(ctx, ch.ID, k.UID, session); err != nil || b.val(`SELECT status FROM cards WHERE uid=$1`, k.UID) != "expired" {
		t.Error("khách bỏ dở thì phiên hết hạn", err)
	}
	o.result = nil

	for _, v := range []struct {
		err  error
		code int
	}{{gateway.ErrIgnored, 200}, {errors.New("thân hỏng"), 400}} {
		o.parse = v.err
		if r := s.HandleWebhook(ctx, ch.UID, gateway.WebhookRequest{}); r.Status != v.code {
			t.Error(v.err, r)
		}
	}
	o.parse = nil

	// Trừ thẻ mà cổng trả kết quả của mã khác: không được tính là đã trả.
	o.charge = func(r gateway.Result) gateway.Result { r.Ref = "khac"; return r }
	_, _, err = s.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "c1", AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: card})
	if err == nil || b.val(`SELECT status FROM payments WHERE request_id='c1'`) != "pending" {
		t.Error("phải để chờ hỏi lại", err)
	}
	o.charge = nil
	// Cổng từ chối thẳng: hỏng hẳn. Ghi lại không được thì báo lỗi để gửi lại.
	lost, err := b.s.SetupCard(ctx, b.me, CardRequest{AccountRef: "u1", Channel: "main"})
	b.must(err)
	b.mock.SaveCard(lost.UID, "the-la")
	_, _, err = b.s.OnCardReturn(ctx, lost.UID)
	b.must(err)
	n := 0
	b.sweep(func(ctx context.Context) error {
		n++
		p, _, err := s.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "tc" + strconv.Itoa(n), AccountRef: "u1", Amount: 5000, Currency: "VND", CardID: lost.UID})
		if err == nil && p.Status != "failed" {
			t.Error(p.Status)
		}
		return err
	})
	o.create = errors.New("sập")
	b.sweep(func(ctx context.Context) error {
		n++
		p, _, err := s.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "tc" + strconv.Itoa(n), Amount: 5000, Currency: "VND", Channel: "main", Flow: FlowDirect})
		if err == nil && p.Status != "failed" {
			t.Error(p.Status)
		}
		return err
	})
	o.create = nil
	_, ref := b.buy("q1")
	o.query = func(r gateway.Result) gateway.Result { r.Ref = "khac"; return r }
	tx, err := s.GetTransaction(ctx, b.id, ref)
	b.must(err)
	if _, err := s.QueryProvider(ctx, tx); err == nil || !strings.Contains(err.Error(), "mã khác") {
		t.Error(err)
	}
	o.query = nil

	uid, ref := b.buy("r1")
	b.pay(ref)
	for _, r := range []func() (gateway.RefundResult, error){
		func() (gateway.RefundResult, error) { return gateway.RefundResult{Status: "la"}, nil },
		func() (gateway.RefundResult, error) {
			return gateway.RefundResult{}, &gateway.Rejection{Code: "x", Message: strings.Repeat("dài ", 200)}
		},
	} {
		o.refund = r
		if _, _, err := s.CreateRefund(ctx, b.me, uid, GatewayRefundRequest{RequestID: "f" + b.val(`SELECT count(*) FROM refunds`), Amount: 1000}); err != nil {
			t.Error(err)
		}
	}
	if got := b.val(`SELECT string_agg(status, ' ' ORDER BY id) FROM refunds`); got != "pending failed" {
		t.Error("lạ thì chờ, từ chối thì hỏng", got)
	}
	o.refund = nil

	o.remove = errors.New("sập")
	b.must(s.RemoveCard(ctx, by, b.id, card))
	if b.val(`SELECT detach_at > now() FROM cards WHERE uid=$1`, card) != "true" {
		t.Error("gỡ ở cổng hỏng thì phải làm lại sau")
	}
	for i, q := range []string{`UPDATE channels SET secrets=jsonb_set(secrets,'{secret}','"hỏng"')`, `SELECT 1`} {
		b.sql(q)
		b.sql(`UPDATE cards SET detach_at=now() WHERE uid=$1`, card)
		if _, err := s.RunAutopays(ctx); err != nil {
			t.Error(i, err)
		}
	}
	// Lý do từ chối dài, có ký tự lạ vẫn lưu được.
	id := b.val(`SELECT id FROM transactions WHERE status='pending' LIMIT 1`)
	b.sql(`UPDATE transactions SET description='x' WHERE id=$1::bigint`, id)
	var txID int64
	b.must(b.db.QueryRow(ctx, `SELECT $1::bigint`, id).Scan(&txID))
	b.must(s.markCreateFailed(ctx, txID, &gateway.Rejection{Code: "x", Message: strings.Repeat("a\x00", 300)}))
}

// Hai yêu cầu giống nhau tới cùng lúc: một bên thắng, bên kia nhận lại đúng kết quả đó.
func TestSameMoment(t *testing.T) {
	b := newBench(t)
	s, ctx, by := b.s, b.ctx, audit.CLI
	card := b.card("u1")
	r := PaymentRequest{RequestID: "p1", Amount: 5000, Currency: "VND"}
	first, _, err := s.CreatePayment(ctx, b.me, r)
	b.must(err)
	b.sql(`UPDATE payments SET request_id='p2' WHERE request_id='p1'`)
	b.race(func(tx pgx.Tx) { exec(b, tx, `UPDATE payments SET request_id='p1' WHERE request_id='p2'`) }, func() {
		if p, created, err := s.CreatePayment(ctx, b.me, r); err != nil || created || p.UID != first.UID {
			t.Error(p, created, err)
		}
	})
	a := AutopayRequest{RequestID: "a1", AccountRef: "u1", CardID: card, Type: TypeSchedule, Every: "month", Amount: 5000}
	_, _, err = s.CreateAutopay(ctx, by, b.me, a)
	b.must(err)
	b.sql(`UPDATE autopays SET request_id='a2'`)
	b.race(func(tx pgx.Tx) { exec(b, tx, `UPDATE autopays SET request_id='a1'`) }, func() {
		if _, created, err := s.CreateAutopay(ctx, by, b.me, a); err != nil || created {
			t.Error(created, err)
		}
	})
	a.RequestID = "a3" // thẻ bị gỡ đúng lúc đang tạo lịch
	b.race(func(tx pgx.Tx) { exec(b, tx, `UPDATE cards SET status='removed'`) }, func() {
		_, _, err := s.CreateAutopay(ctx, by, b.me, a)
		b.refused(err, CodeInvalid, "đã gỡ")
	})

	// Hai lần bấm trả tiền cùng lúc.
	h, _, err := s.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "h1", Amount: 5000, Currency: "VND"})
	b.must(err)
	_, err = s.StartPayment(ctx, h.UID, "main", "")
	b.must(err)
	ref := b.ref(h.UID)
	b.sql(`UPDATE transactions SET request_id='khac', payment_id=NULL WHERE ref=$1`, ref)
	b.race(func(tx pgx.Tx) {
		exec(b, tx, `UPDATE transactions SET request_id=$2, payment_id=$3, pay_url='' WHERE ref=$1`, ref, attemptPrefix+h.UID+":1", h.ID)
	}, func() {
		_, err := s.StartPayment(ctx, h.UID, "main", "")
		b.refused(err, CodeProvider, "sau vài giây")
	})
	_, err = s.StartPayment(ctx, h.UID, "main", "") // lần đầu còn đang gọi cổng
	b.refused(err, CodeProvider, "sau vài giây")
	b.sql(`UPDATE transactions SET status='failed', created_at=now()-interval '1 hour' WHERE ref=$1`, ref)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, currency, status, expires_at) SELECT merchant_id, channel_id, payment_id, 'L'||i, 'L'||i, '', amount, currency, 'failed', expires_at FROM transactions, generate_series(1,$2::int) i WHERE ref=$1`, ref, maxAttempts)
	_, err = s.StartPayment(ctx, h.UID, "main", "")
	b.refused(err, CodeInvalid, "quá nhiều lần")

	// Lần hoàn vừa có kết quả từ cổng trong lúc người quản trị kết luận.
	uid, ref := b.buy("r1")
	b.pay(ref)
	b.mock.SetRefund(mock.RefundPending)
	f, _, err := s.CreateRefund(ctx, b.me, uid, GatewayRefundRequest{RequestID: "f1", Amount: 1000})
	b.must(err)
	b.sql(`UPDATE refunds SET sent_at=now()-interval '2 days'`)
	b.race(func(tx pgx.Tx) { exec(b, tx, `UPDATE refunds SET status='succeeded', finished_at=now()`) }, func() {
		_, err := s.CloseRefund(ctx, by, b.id, f.ID, true, "xem rồi")
		b.refused(err, CodeInvalid, "vừa có kết quả")
	})

	// Mã giao dịch trùng thì đổi mã khác; trùng mãi thì báo lỗi.
	same := true
	s2 := b.with(b.mock)
	s2.newRef = func(now time.Time) string {
		if same {
			same = false
			return ref
		}
		return newRef(now)
	}
	p, _, err := s2.CreatePayment(ctx, b.me, PaymentRequest{RequestID: "trung", AccountRef: "u1", Amount: 5000, Currency: "VND", Channel: "main", Flow: FlowDirect})
	if err != nil || p.Status != "pending" || b.ref(p.UID) == ref {
		t.Error(p, err)
	}
	b.must(pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error { return settleInvoice(ctx, tx, 99) })) // tiến trình khác đã ghi nhận
	b.must(s.finishClosing(ctx, b.id))                                                            // vừa đổi ý
}

func TestAutopayOutcomes(t *testing.T) {
	b := newBench(t)
	s, ctx := b.s, b.ctx
	card := b.card("u1")
	b.must(s.SetCreditRule(ctx, audit.CLI, b.id, "VND", "xu", CreditConfig{PerAmount: 1000, Credits: 1}))
	a, _, err := s.CreateAutopay(ctx, audit.CLI, b.me, AutopayRequest{RequestID: "a1", AccountRef: "u1", CardID: card, Type: TypeSchedule, Every: "month", Amount: 5000, Credit: true})
	b.must(err)
	b.must(s.RemoveCreditRule(ctx, audit.CLI, b.id, "VND"))
	run := func(set string) {
		t.Helper()
		b.sql(`UPDATE autopays SET next_run_at=now(), status='active', paused_reason='', running=false, failures=0, ` + set)
		_, err := s.RunAutopays(ctx)
		b.must(err)
	}
	run(`amount=5000`) // quy tắc credit vừa bị bỏ: kỳ này hỏng, báo lý do
	if got := b.val(`SELECT failures||' '||running FROM autopays`); got != "1 false" {
		t.Error(got)
	}
	// Bị dừng trước khi kịp trừ thẻ.
	b.sql(`UPDATE autopays SET running=true, seq=seq+1, check_at=now(), status='paused'`)
	_, err = s.RunAutopays(ctx)
	b.must(err)
	if got := b.val(`SELECT running FROM autopays`); got != "false" {
		t.Error("phải nhả lượt")
	}
	// Kỳ trước để lâu không có kết quả.
	b.sql(`UPDATE autopays SET running=true, seq=seq+1, check_at=now(), status='active', failures=0, credit=false`)
	b.sql(`INSERT INTO payments (merchant_id, uid, request_id, request_hash, amount, currency, status, expires_at) SELECT merchant_id, 'pay_x', $1||uid||':'||seq, '', amount, 'VND', 'expired', now() FROM autopays`, autopayPrefix)
	_, err = s.RunAutopays(ctx)
	b.must(err)
	if got := b.val(`SELECT failures||' '||running FROM autopays`); got != "1 false" {
		t.Error(got)
	}
	// Hỏng lần cuối thì tạm dừng và báo merchant; database hỏng giữa chừng thì làm lại trọn vẹn.
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE autopays SET running=true, status='active', failures=$1`, maxFailures-1)
		cur, err := s.GetAutopay(b.ctx, b.id, a.UID)
		b.must(err)
		return s.finishAutopay(ctx, cur, false, "insufficient_funds")
	})
	if got := b.val(`SELECT status||' '||paused_reason FROM autopays`); got != "paused insufficient_funds" {
		t.Error(got)
	}
}

// failAfter là nơi nhận chỉ ghi được n byte đầu.
type failAfter struct{ n int }

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n -= len(p); f.n < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestExportInterrupted(t *testing.T) {
	b := newBench(t)
	b.sql(`INSERT INTO audit_logs (merchant_id, actor, action, target, detail) SELECT $1, 'x', 'y', md5(i::text), md5(i::text||'a') FROM generate_series(1,2500) i`, b.id)
	beats, full := 0, &failAfter{1 << 30}
	b.must(b.s.Export(b.ctx, audit.CLI, b.id, full, func() { beats++ }))
	if beats < 2 {
		t.Error("việc dài phải báo còn sống", beats)
	}
	for n := 0; n < 1<<30-full.n; n += 4096 {
		if err := b.s.Export(b.ctx, audit.CLI, b.id, &failAfter{n}, func() {}); err == nil {
			t.Errorf("người tải ngắt ở byte %d mà không báo lỗi", n)
		}
	}
}

func TestRefundEdges(t *testing.T) {
	b := newBench(t)
	s, ctx := b.s, b.ctx
	look := func(ref, want string) {
		t.Helper()
		tx, err := s.GetTransaction(ctx, b.id, ref)
		b.must(err)
		if r, err := s.Refundable(ctx, tx); err != nil || !strings.Contains(r.Blocked, want) {
			t.Error(r, err)
		}
	}
	uid, ref := b.buy("p1")
	b.pay(ref)
	b.sql(`UPDATE transactions SET paid_currency='USD' WHERE ref=$1`, ref)
	look(ref, "sai tiền tệ")
	b.sql(`UPDATE transactions SET paid_currency='VND' WHERE ref=$1`, ref)
	_, old := b.buy("p2")
	b.sql(`UPDATE transactions SET payment_id=NULL, account_ref='u' WHERE ref=$1`, old)
	look(old, "bản cũ")

	// Lần hoàn báo xong rồi cổng đổi ý: tiền quay về, khoản trả trùng lại phải nhắc.
	_, _, err := s.CreateRefund(ctx, b.me, uid, GatewayRefundRequest{RequestID: "f1", Amount: 5000})
	b.must(err)
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE refunds SET status='succeeded', finished_at=now()`)
		f, err := scanRefund(b.db.QueryRow(b.ctx, refundSelect+`WHERE f.request_id='f1'`))
		b.must(err)
		return s.finishRefund(ctx, f, "failed", "x", "", "")
	})
	// Giao dịch lệch tiền bị từ chối rồi hoàn: chưa có credit nào để thu lại.
	odd, oref := b.buy("p3", func(r *PaymentRequest) { r.Credit = &CreditRequest{Amount: 5, Unit: "xu"} })
	body, h := mock.Sign(benchSecret, oref, gateway.StatusPaid, 4000, "VND")
	b.must(b.hook(ctx, body, h))
	body, h = mock.Sign(benchSecret, oref, gateway.StatusPaid, 4500, "VND") // cổng báo nhận thêm
	b.sweep(func(ctx context.Context) error {
		b.sql(`UPDATE transactions SET paid_amount=4000 WHERE ref=$1`, oref)
		return b.hook(ctx, body, h)
	})
	b.must(s.ResolveReview(ctx, audit.CLI, b.id, oref, false, "x"))
	if _, _, err := s.CreateRefund(ctx, b.me, odd, GatewayRefundRequest{RequestID: "f3", Amount: 1000, TransactionRef: oref}); err != nil {
		t.Error(err)
	}
	if got := b.val(`SELECT status FROM refunds WHERE request_id='f3'`); got != "succeeded" {
		t.Error(got)
	}
	_, err = s.SyncNow(ctx, audit.CLI, b.id, oref)
	b.refused(err, CodeInvalid, "đã chốt")
	// Khoản đã trả rồi mà lần thử khác của nó hỏng: vẫn là đã trả.
	two, tref := b.buy("p4")
	b.pay(tref)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, currency, status, expires_at) SELECT merchant_id, channel_id, payment_id, 'LANHAI', 'L2', '', amount, currency, 'pending', expires_at FROM transactions WHERE ref=$1`, tref)
	body, h = mock.Sign(benchSecret, "LANHAI", gateway.StatusFailed, 5000, "VND")
	b.must(b.hook(ctx, body, h))
	if got := b.val(`SELECT status FROM payments WHERE uid=$1`, two); got != "paid" {
		t.Error(got)
	}
	// Quy tắc credit không tính được cho số thật nhận: duyệt được tiền, credit là 0.
	b.must(s.SetCreditRule(ctx, audit.CLI, b.id, "VND", "xu", CreditConfig{PerAmount: 1, Credits: 1}))
	cp, cref := b.buy("p5", func(r *PaymentRequest) { r.Credit = &CreditRequest{} })
	body, h = mock.Sign(benchSecret, cref, gateway.StatusPaid, 9000, "VND")
	b.must(b.hook(ctx, body, h))
	b.sql(`UPDATE credit_rules SET config='{"per_amount":1,"credits":999999999999999}'`)
	b.must(s.ResolveReview(ctx, audit.CLI, b.id, cref, true, "x"))
	if got := b.val(`SELECT status||' '||credit_amount FROM payments WHERE uid=$1`, cp); got != "paid 0" {
		t.Error(got)
	}
	// Lần hoàn làm ở trang cổng còn chờ: hỏi lại nhiều lần không ghi thêm dòng nào.
	tx, err := s.GetTransaction(ctx, b.id, ref)
	b.must(err)
	b.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*r = append(*r, gateway.SeenRefund{ID: "NGOAI", Amount: 100, Status: gateway.StatusPending})
	})
	for range 2 {
		_, _, err = s.SyncReversals(ctx, tx)
		b.must(err)
	}
	if n := b.val(`SELECT count(*) FROM refunds WHERE provider_refund_id='NGOAI'`); n != "1" {
		t.Error(n)
	}
}

// Khoá không mở được thì mọi chỗ cần nó phải dừng, không được chạy tiếp với giá trị rỗng.
func TestBrokenSecret(t *testing.T) {
	b := newBench(t)
	// Khoá của merchant vừa ngừng dùng: lệnh kiểm tra đếm đúng các mục phải niêm phong lại mà không sửa gì.
	_, err := b.s.CreateAPIKey(b.ctx, audit.CLI, b.id, NewAPIKey{Name: "ký", Scopes: []string{ScopeRead}})
	b.must(err)
	b.must(pgx.BeginFunc(b.ctx, b.db, func(tx pgx.Tx) error { return b.s.box.Replace(b.ctx, tx, b.id) }))
	for range 2 {
		if n, err := b.s.VerifySecrets(b.ctx, mustRing(t)); err != nil || n != 2 {
			t.Error(n, err)
		}
	}
	b.sql(`UPDATE channels SET secrets=jsonb_set(secrets,'{secret}','"hỏng"')`)
	p, _, err := b.s.CreatePayment(b.ctx, b.me, PaymentRequest{RequestID: "p", Amount: 5000, Currency: "VND", Channel: "main", Flow: FlowDirect})
	if err == nil {
		t.Error("phải báo lỗi", p.Status)
	}
	closed := Channel{UID: closedUID + "1", Provider: "mock"}
	if _, _, err := b.s.open(b.ctx, closed); !IsCode(err, CodeDisabled) {
		t.Error("kênh đã xoá key không được mở", err)
	}
}
