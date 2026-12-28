package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

type Transaction struct {
	ID, MerchantID, ChannelID                     int64
	ChannelCode, Ref, RequestID, AccountRef       string
	Amount                                        int64
	PaidAmount                                    *int64
	PaidCurrency                                  string
	Currency, Description, ReturnURL, Status      string
	FailureReason, ProviderOrderID, ProviderTxnID string
	PayURL, QRData                                string
	CardUID, AutopayUID                           string // rỗng nếu khách tự thanh toán
	PaymentUID, PaymentReturnURL, PaymentFlow     string // rỗng: nạp số dư
	paymentID                                     int64
	card                                          gateway.Card
	ExpiresAt, CreatedAt                          time.Time
	PaidAt                                        *time.Time
}

const txSelect = `SELECT t.id, t.merchant_id, t.channel_id, c.code, t.ref, t.request_id, t.account_ref, t.amount,
	t.paid_amount, t.paid_currency, t.currency, t.description, t.return_url, t.status, t.failure_reason, t.provider_order_id,
	t.provider_txn_id, t.pay_url, t.qr_data, t.expires_at, t.created_at, t.paid_at,
	coalesce(k.uid,''), coalesce(k.customer_id,''), coalesce(k.method_id,''), coalesce(a.uid,''), coalesce(p.uid,''), coalesce(p.return_url,''), coalesce(p.flow,''), coalesce(t.payment_id,0)
	FROM transactions t JOIN channels c ON c.id = t.channel_id LEFT JOIN cards k ON k.id = t.card_id LEFT JOIN autopays a ON a.id = t.autopay_id LEFT JOIN payments p ON p.id = t.payment_id `

func scanTx(row pgx.Row) (t Transaction, err error) {
	err = row.Scan(&t.ID, &t.MerchantID, &t.ChannelID, &t.ChannelCode, &t.Ref, &t.RequestID, &t.AccountRef, &t.Amount,
		&t.PaidAmount, &t.PaidCurrency, &t.Currency, &t.Description, &t.ReturnURL, &t.Status, &t.FailureReason, &t.ProviderOrderID,
		&t.ProviderTxnID, &t.PayURL, &t.QRData, &t.ExpiresAt, &t.CreatedAt, &t.PaidAt,
		&t.CardUID, &t.card.Customer, &t.card.Method, &t.AutopayUID, &t.PaymentUID, &t.PaymentReturnURL, &t.PaymentFlow, &t.paymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errf(CodeNotFound, "không có giao dịch này")
	}
	return t, err
}

type TopupRequest struct {
	RequestID   string `json:"request_id"`
	AccountRef  string `json:"account_ref"`
	Channel     string `json:"channel"`
	Amount      int64  `json:"amount"`
	Description string `json:"description"`
	ReturnURL   string `json:"return_url"`
	ClientIP    string `json:"client_ip"`
	CardID      string `json:"card_id"` // trừ ngay thẻ đã lưu, không cần khách thao tác

	autopayID int64
	paymentID int64 // lần thử của một thanh toán: không cộng vào ví
}

// autopayPrefix dành riêng cho request_id của các lượt tự nạp.
const autopayPrefix = "autopay:"

func checkText(name, v string, max int, required bool) error {
	if required && strings.TrimSpace(v) == "" {
		return errf(CodeInvalid, "thiếu %s", name)
	}
	if utf8.RuneCountInString(v) > max || !utf8.ValidString(v) || strings.ContainsFunc(v, func(c rune) bool { return c < ' ' }) {
		return errf(CodeInvalid, "%s quá %d ký tự hoặc có ký tự điều khiển", name, max)
	}
	return nil
}

func checkReturnURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || len(raw) > 1000 {
		return errf(CodeInvalid, "return_url phải là URL http(s)")
	}
	return nil
}

func (r *TopupRequest) validate() error {
	if err := errors.Join(checkText("request_id", r.RequestID, 100, true), checkText("account_ref", r.AccountRef, 100, r.paymentID == 0),
		checkText("channel", r.Channel, 50, true), checkText("description", r.Description, 200, false), checkReturnURL(r.ReturnURL)); err != nil {
		return errf(CodeInvalid, "%s", err.Error())
	}
	if r.ClientIP == "" {
		r.ClientIP = "127.0.0.1"
	} else if _, err := netip.ParseAddr(r.ClientIP); err != nil {
		return errf(CodeInvalid, "client_ip không hợp lệ")
	}
	return nil
}

// newRef: yymmdd theo giờ Việt Nam + 9 chữ số ngẫu nhiên. Dạng số 15 chữ số vừa
// với orderCode của payOS và tiền tố ngày của ZaloPay.
func newRef(now time.Time) string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000_000))
	if err != nil {
		panic(err)
	}
	return now.In(vnTime).Format("060102") + fmt.Sprintf("%09d", n)
}

// CreateTopup tạo giao dịch và lấy link thanh toán. created=false nghĩa là
// request_id đã có và giao dịch cũ được trả lại.
func (s *Service) CreateTopup(ctx context.Context, caller Caller, r TopupRequest) (t Transaction, created bool, err error) {
	if r.autopayID == 0 && (strings.HasPrefix(r.RequestID, autopayPrefix) || strings.HasPrefix(r.RequestID, attemptPrefix)) {
		return t, false, errf(CodeInvalid, "request_id không được bắt đầu bằng %q hoặc %q", autopayPrefix, attemptPrefix)
	}
	if err := s.checkReturnOrigin(ctx, caller.MerchantID, r.ReturnURL, false); err != nil {
		return t, false, err
	}
	return s.createTx(ctx, caller, r)
}

// createTx dùng chung cho nạp số dư và cho từng lần thử của một thanh toán.
func (s *Service) createTx(ctx context.Context, caller Caller, r TopupRequest) (t Transaction, created bool, err error) {
	var card Card
	if r.CardID != "" {
		if card, err = s.GetCard(ctx, caller.MerchantID, r.CardID); err != nil {
			return t, false, err
		}
		if card.AccountRef != r.AccountRef {
			return t, false, errf(CodeNotFound, "tài khoản này không có thẻ %s", r.CardID)
		}
		if r.Channel == "" {
			r.Channel = card.Channel
		}
		if r.Channel != card.Channel {
			return t, false, errf(CodeInvalid, "thẻ này thuộc kênh %s", card.Channel)
		}
	}
	if err := r.validate(); err != nil {
		return t, false, err
	}
	// Tra trước: gửi lại vẫn phải nhận giao dịch cũ dù kênh vừa bị tắt.
	if t, err := s.existing(ctx, caller.MerchantID, r); err == nil || !IsCode(err, CodeNotFound) {
		return t, false, err
	}
	ch, err := s.channel(ctx, `merchant_id=$1 AND code=$2`, caller.MerchantID, r.Channel)
	if err != nil {
		return t, false, err
	}
	if !ch.Enabled {
		return t, false, errf(CodeDisabled, "kênh %s đang tắt", ch.Code)
	}
	if r.Amount < ch.MinAmount || r.Amount > ch.MaxAmount {
		return t, false, errf(CodeOutOfRange, "số tiền phải từ %d đến %d %s", ch.MinAmount, ch.MaxAmount, ch.Currency)
	}
	if r.CardID != "" && card.Status != CardActive {
		return t, false, errf(CodeInvalid, "thẻ chưa lưu xong hoặc đã gỡ")
	}
	p, cfg, err := s.open(ctx, ch)
	if err != nil {
		return t, false, err
	}
	vault, ok := p.(gateway.CardVault)
	if r.CardID != "" && !ok {
		return t, false, errf(CodeInvalid, "cổng của kênh %s không hỗ trợ thẻ đã lưu", ch.Code)
	}

	now := time.Now()
	req := gateway.PaymentRequest{AccountRef: r.AccountRef, Description: r.Description, ClientIP: r.ClientIP,
		Amount: r.Amount, Currency: ch.Currency, NotifyURL: s.WebhookURL(ch), CreatedAt: now, ExpiresAt: now.Add(paymentTTL)}
	var id int64
	for attempt := 0; ; attempt++ {
		req.Ref = newRef(now)
		err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if r.CardID != "" && r.paymentID == 0 { // thanh toán đã tính hạn mức lúc tạo
				if err := chargeLimit(ctx, tx, caller, ch.Currency, r.Amount); err != nil {
					return err
				}
			}
			return tx.QueryRow(ctx, `INSERT INTO transactions (merchant_id, api_key_id, channel_id, ref, request_id,
			account_ref, amount, currency, description, return_url, expires_at, created_at, card_id, autopay_id, payment_id)
			VALUES ($1,nullif($2::bigint,0),$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,nullif($13::bigint,0),nullif($14::bigint,0),nullif($15::bigint,0))
			ON CONFLICT ON CONSTRAINT transactions_request_key DO NOTHING RETURNING id`,
				caller.MerchantID, caller.APIKeyID, ch.ID, req.Ref, r.RequestID, r.AccountRef, r.Amount, ch.Currency,
				r.Description, r.ReturnURL, req.ExpiresAt, now, card.ID, r.autopayID, r.paymentID).Scan(&id)
		})
		if uniqueViolation(err, "transactions_ref_key") && attempt < 5 {
			continue
		}
		break
	}
	if errors.Is(err, pgx.ErrNoRows) { // request khác cùng request_id vừa thắng
		t, err = s.existing(ctx, caller.MerchantID, r)
		return t, false, err
	}
	if err != nil {
		return t, false, err
	}

	// Người gọi ngắt kết nối cũng không được bỏ dở giữa chừng.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerTimeout+5*time.Second)
	defer cancel()
	if r.CardID != "" {
		return s.charge(ctx, vault, cfg, id, ch.ID, req, card)
	}
	req.ReturnURL = s.publicURL + "/return/" + req.Ref
	pctx, pcancel := context.WithTimeout(ctx, providerTimeout)
	pay, perr := p.CreatePayment(pctx, cfg, req)
	pcancel()
	if perr != nil {
		s.log.Error("tạo thanh toán lỗi", "ref", req.Ref, "provider", ch.Provider, "err", perr)
		if err := s.markCreateFailed(ctx, id, perr); err != nil {
			return t, true, err
		}
		return t, true, errf(CodeProvider, "cổng thanh toán từ chối hoặc không phản hồi (ref %s)", req.Ref)
	}
	// Không đụng tới status: webhook có thể đã đến trước.
	if _, err := s.db.Exec(ctx, `UPDATE transactions SET pay_url=$2, qr_data=$3, provider_order_id=$4, updated_at=now()
		WHERE id=$1`, id, pay.PayURL, pay.QRData, pay.ProviderOrderID); err != nil {
		return t, true, err
	}
	t, err = scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.id=$1`, id))
	return t, true, err
}

// charge trừ thẻ cho giao dịch vừa ghi. Chưa rõ kết quả thì để chờ cho bộ quét tra
// lại, vì báo thất bại sẽ khiến lượt sau trừ tiền lần nữa.
func (s *Service) charge(ctx context.Context, v gateway.CardVault, cfg gateway.Config, id, channelID int64, req gateway.PaymentRequest, card Card) (t Transaction, created bool, err error) {
	pctx, cancel := context.WithTimeout(ctx, providerTimeout)
	orderID, res, perr := v.ChargeCard(pctx, cfg, req, card.ref)
	cancel()
	if _, rejected := errors.AsType[*gateway.Rejection](perr); rejected {
		err = s.markCreateFailed(ctx, id, perr)
	} else if perr == nil {
		if res.Ref != req.Ref {
			return t, true, fmt.Errorf("cổng trả kết quả của mã khác: %q", res.Ref)
		}
		if _, err = s.db.Exec(ctx, `UPDATE transactions SET provider_order_id=$2, updated_at=now() WHERE id=$1`, id, orderID); err == nil {
			_, err = s.settle(ctx, channelID, res, "card")
		}
	}
	if perr != nil {
		s.log.Error("trừ thẻ lỗi", "ref", req.Ref, "err", perr)
	}
	if err != nil {
		return t, true, err
	}
	t, err = scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.id=$1`, id))
	return t, true, err
}

// Unreachable là ghi chú của lần tạo thất bại mà cổng không trả lời, khác với cổng từ chối. Bộ giám sát dựa vào nó.
const Unreachable = "không gọi được cổng"

func (s *Service) markCreateFailed(ctx context.Context, id int64, cause error) error {
	note := Unreachable
	if r, ok := errors.AsType[*gateway.Rejection](cause); ok {
		note = r.Error()
		if rs := []rune(note); len(rs) > 300 {
			note = string(rs[:300])
		}
		note = strings.ReplaceAll(strings.ToValidUTF8(note, "?"), "\x00", "?")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE transactions SET status='failed', failure_reason='create_failed', updated_at=now()
			WHERE id=$1 AND status='pending'`, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.addEvent(ctx, tx, id, "pending", "failed", "create", note)
	})
}

func (s *Service) existing(ctx context.Context, merchantID int64, r TopupRequest) (Transaction, error) {
	t, err := scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.merchant_id=$1 AND t.request_id=$2`, merchantID, r.RequestID))
	if err != nil {
		return t, err
	}
	if t.ChannelCode != r.Channel || t.AccountRef != r.AccountRef || t.Amount != r.Amount ||
		t.Description != r.Description || t.ReturnURL != r.ReturnURL || t.CardUID != r.CardID {
		return Transaction{}, errf(CodeConflict, "request_id đã dùng cho một yêu cầu khác")
	}
	return t, nil
}

func (s *Service) GetTransaction(ctx context.Context, merchantID int64, ref string) (Transaction, error) {
	return scanTx(s.db.QueryRow(ctx, txSelect+`WHERE t.merchant_id=$1 AND t.ref=$2`, merchantID, ref))
}

type Filter struct {
	Status, AccountRef, Channel, After string // After: ref cuối của trang trước
	Search                             string // khớp chính xác mã giao dịch, mã yêu cầu, mã của cổng hoặc tài khoản
	From, To                           *time.Time
	Limit                              int
}

func (s *Service) ListTransactions(ctx context.Context, merchantID int64, f Filter) ([]Transaction, error) {
	var before *int64
	if f.After != "" {
		t, err := s.GetTransaction(ctx, merchantID, f.After)
		if err != nil {
			return nil, err
		}
		before = &t.ID
	}
	rows, err := s.db.Query(ctx, txSelect+`WHERE t.merchant_id=$1
		AND ($2 = '' OR t.status = $2) AND ($3 = '' OR t.account_ref = $3) AND ($4 = '' OR c.code = $4)
		AND ($5::timestamptz IS NULL OR t.created_at >= $5) AND ($6::timestamptz IS NULL OR t.created_at < $6)
		AND ($7::bigint IS NULL OR t.id < $7)
		AND ($9 = '' OR $9 IN (t.ref, t.request_id, t.provider_txn_id, t.account_ref)) ORDER BY t.id DESC LIMIT $8`,
		merchantID, f.Status, f.AccountRef, f.Channel, f.From, f.To, before, f.Limit, f.Search)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) { return scanTx(r) })
}

type Balance struct {
	Currency string `json:"currency"`
	Balance  int64  `json:"balance"`
}

func (s *Service) Balances(ctx context.Context, merchantID int64, account string) ([]Balance, error) {
	rows, err := s.db.Query(ctx, `SELECT currency, balance FROM wallets WHERE merchant_id=$1 AND account_ref=$2 ORDER BY currency`, merchantID, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Balance])
}

// IsCode cho biết err có phải lỗi nghiệp vụ mang mã code hay không.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// FindForRecon trả giao dịch của kênh có mã trong file, cộng với mọi giao dịch đã cộng tiền trong kỳ.
func (s *Service) FindForRecon(ctx context.Context, channelID int64, refs, providerIDs []string, from, to time.Time) ([]Transaction, error) {
	rows, err := s.db.Query(ctx, txSelect+`WHERE t.channel_id=$1 AND (t.ref = ANY($2) OR (t.provider_txn_id <> '' AND t.provider_txn_id = ANY($3))
		OR (t.status='paid' AND t.paid_at >= $4 AND t.paid_at < $5)) ORDER BY t.id`, channelID, refs, providerIDs, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) { return scanTx(r) })
}
