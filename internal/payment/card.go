package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	CardPending = "pending"
	CardActive  = "active"
)

// Card là thẻ khách đã lưu ở phía cổng.
type Card struct {
	ID         int64     `json:"-"`
	UID        string    `json:"id"`
	AccountRef string    `json:"account_ref"`
	Channel    string    `json:"channel"`
	Currency   string    `json:"currency"`
	Status     string    `json:"status"`
	Brand      string    `json:"brand,omitempty"`
	Last4      string    `json:"last4,omitempty"`
	ExpMonth   int       `json:"exp_month,omitempty"`
	ExpYear    int       `json:"exp_year,omitempty"`
	SetupURL   string    `json:"setup_url,omitempty"`
	CreatedAt  time.Time `json:"created_at"`

	merchantID, channelID int64
	returnURL, sessionID  string
	ref                   gateway.Card
}

const cardSelect = `SELECT k.id, k.uid, k.account_ref, c.code, c.currency, k.status, k.brand, k.last4, k.exp_month, k.exp_year,
	CASE WHEN k.status='pending' THEN k.setup_url ELSE '' END, k.created_at, k.merchant_id, k.channel_id, k.return_url, k.session_id,
	k.customer_id, k.method_id FROM cards k JOIN channels c ON c.id = k.channel_id `

func scanCard(row pgx.Row) (k Card, err error) {
	err = row.Scan(&k.ID, &k.UID, &k.AccountRef, &k.Channel, &k.Currency, &k.Status, &k.Brand, &k.Last4, &k.ExpMonth, &k.ExpYear,
		&k.SetupURL, &k.CreatedAt, &k.merchantID, &k.channelID, &k.returnURL, &k.sessionID, &k.ref.Customer, &k.ref.Method)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errf(CodeNotFound, "không có thẻ này")
	}
	return k, err
}

func (s *Service) GetCard(ctx context.Context, merchantID int64, uid string) (Card, error) {
	return scanCard(s.db.QueryRow(ctx, cardSelect+`WHERE k.merchant_id=$1 AND k.uid=$2`, merchantID, uid))
}

// ListCards trả thẻ đang dùng được; account rỗng là mọi tài khoản.
func (s *Service) ListCards(ctx context.Context, merchantID int64, account string) ([]Card, error) {
	rows, err := s.db.Query(ctx, cardSelect+`WHERE k.merchant_id=$1 AND ($2 = '' OR k.account_ref=$2) AND k.status='active' ORDER BY k.id DESC LIMIT 200`, merchantID, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Card, error) { return scanCard(r) })
}

type CardRequest struct {
	AccountRef string `json:"account_ref"`
	Channel    string `json:"channel"`
	ReturnURL  string `json:"return_url"`
}

// vault mở kênh của một cổng có hỗ trợ lưu thẻ.
func (s *Service) vault(ctx context.Context, ch Channel) (gateway.CardVault, gateway.Config, error) {
	p, cfg, err := s.open(ctx, ch)
	if err != nil {
		return nil, cfg, err
	}
	v, ok := p.(gateway.CardVault)
	if !ok {
		return nil, cfg, errf(CodeInvalid, "cổng của kênh %s không hỗ trợ lưu thẻ", ch.Code)
	}
	return v, cfg, nil
}

// SetupCard tạo trang của cổng để khách nhập thẻ. Không trừ tiền.
func (s *Service) SetupCard(ctx context.Context, caller Caller, r CardRequest) (Card, error) {
	if err := errors.Join(checkText("account_ref", r.AccountRef, 100, true), checkText("channel", r.Channel, 50, true), checkReturnURL(r.ReturnURL)); err != nil {
		return Card{}, errf(CodeInvalid, "%s", err.Error())
	}
	if err := s.checkReturnOrigin(ctx, caller.MerchantID, r.ReturnURL); err != nil {
		return Card{}, err
	}
	ch, err := s.channel(ctx, `merchant_id=$1 AND code=$2`, caller.MerchantID, r.Channel)
	if err != nil {
		return Card{}, err
	}
	if !ch.Enabled {
		return Card{}, errf(CodeDisabled, "kênh %s đang tắt", ch.Code)
	}
	v, cfg, err := s.vault(ctx, ch)
	if err != nil {
		return Card{}, err
	}
	if err := notClosing(ctx, s.db, caller.MerchantID); err != nil {
		return Card{}, err
	}
	uid := "card_" + rand.Text()
	if _, err := s.db.Exec(ctx, `INSERT INTO cards (merchant_id, channel_id, uid, account_ref, return_url) VALUES ($1,$2,$3,$4,$5)`,
		caller.MerchantID, ch.ID, uid, r.AccountRef, r.ReturnURL); err != nil {
		return Card{}, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerTimeout)
	defer cancel()
	ses, perr := v.SetupCard(ctx, cfg, gateway.CardSetup{Ref: uid, ReturnURL: s.publicURL + "/return/card/" + uid, NotifyURL: s.WebhookURL(ch), CreatedAt: time.Now()})
	if perr != nil {
		s.log.Error("tạo phiên lưu thẻ lỗi", "card", uid, "provider", ch.Provider, "err", perr)
		return Card{}, errf(CodeProvider, "cổng thanh toán từ chối hoặc không phản hồi")
	}
	if _, err := s.db.Exec(ctx, `UPDATE cards SET setup_url=$2, session_id=$3 WHERE uid=$1`, uid, ses.URL, ses.ID); err != nil {
		return Card{}, err
	}
	return s.GetCard(ctx, caller.MerchantID, uid)
}

// completeCard hỏi cổng kết quả một phiên lưu thẻ rồi ghi lại.
func (s *Service) completeCard(ctx context.Context, channelID int64, uid, sessionID string) (gateway.Outcome, error) {
	k, err := scanCard(s.db.QueryRow(ctx, cardSelect+`WHERE k.channel_id=$1 AND k.uid=$2`, channelID, uid))
	if IsCode(err, CodeNotFound) || (err == nil && k.sessionID != "" && k.sessionID != sessionID) {
		return gateway.OutcomeNotFound, nil
	}
	if err != nil {
		return gateway.OutcomeError, err
	}
	if k.Status == CardActive || k.ref.Method != "" {
		return gateway.OutcomeDuplicate, nil
	}
	ch, err := s.channel(ctx, `id=$1`, channelID)
	if err != nil {
		return gateway.OutcomeError, err
	}
	v, cfg, err := s.vault(ctx, ch)
	if err != nil {
		return gateway.OutcomeError, err
	}
	ctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	r, err := v.CardResult(ctx, cfg, sessionID)
	if err != nil {
		return gateway.OutcomeError, err
	}
	if r.Ref != uid {
		return gateway.OutcomeError, fmt.Errorf("cổng trả phiên của thẻ khác: %q", r.Ref)
	}
	switch r.Status {
	case gateway.StatusFailed:
		_, err := s.db.Exec(ctx, `UPDATE cards SET status='expired', updated_at=now() WHERE id=$1 AND status='pending'`, k.ID)
		return gateway.OutcomeOK, err
	case gateway.StatusPaid:
	default:
		return gateway.OutcomeOK, nil
	}
	return gateway.OutcomeOK, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Khách nhập xong thẻ sau khi thẻ đã bị xoá: chỉ ghi lại để gỡ ở phía cổng.
		tag, err := tx.Exec(ctx, `UPDATE cards SET customer_id=$2, method_id=$3, detach_at=now() WHERE id=$1 AND status='removed'`, k.ID, r.Card.Customer, r.Card.Method)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		tag, err = tx.Exec(ctx, `UPDATE cards SET status='active', session_id=$2, customer_id=$3, method_id=$4, brand=$5, last4=$6,
			exp_month=$7, exp_year=$8, updated_at=now() WHERE id=$1 AND status IN ('pending','expired')`,
			k.ID, sessionID, r.Card.Customer, r.Card.Method, r.Brand, r.Last4, r.ExpMonth, r.ExpYear)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if k, err = scanCard(tx.QueryRow(ctx, cardSelect+`WHERE k.id=$1`, k.ID)); err != nil {
			return err
		}
		return notify.Enqueue(ctx, tx, k.merchantID, 0, 0, "card.saved", k)
	})
}

// OnCardReturn được gọi khi khách rời trang lưu thẻ.
func (s *Service) OnCardReturn(ctx context.Context, uid string) (k Card, returnURL string, err error) {
	if ctx, err = s.owned(ctx, "cards", "uid", uid); err != nil {
		return k, "", err
	}
	// Đánh dấu bằng updated_at để người lạ mở liên tục không gọi cổng liên tục.
	tag, err := s.db.Exec(ctx, `UPDATE cards SET updated_at=now() WHERE uid=$1 AND status='pending' AND session_id <> ''
		AND (updated_at = created_at OR updated_at < now() - interval '5 seconds')`, uid)
	if err != nil {
		return k, "", err
	}
	if k, err = scanCard(s.db.QueryRow(ctx, cardSelect+`WHERE k.uid=$1`, uid)); err != nil || tag.RowsAffected() == 0 {
		return k, k.returnURL, err
	}
	sctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, err := s.completeCard(sctx, k.channelID, uid, k.sessionID); err != nil {
		s.log.Warn("hỏi kết quả lưu thẻ lỗi", "card", uid, "err", err)
		return k, k.returnURL, nil
	}
	k, err = scanCard(s.db.QueryRow(ctx, cardSelect+`WHERE k.uid=$1`, uid))
	return k, k.returnURL, err
}

// RemoveCard ngừng dùng thẻ ngay và huỷ các lịch tự nạp của nó, rồi mới gỡ ở phía cổng.
func (s *Service) RemoveCard(ctx context.Context, by audit.Actor, merchantID int64, uid string) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE cards SET status='removed', updated_at=now(), detach_at=CASE WHEN method_id <> '' THEN now() END
			WHERE merchant_id=$1 AND uid=$2 AND status <> 'removed' RETURNING id`, merchantID, uid).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeNotFound, "không có thẻ này")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE autopays SET status='cancelled', paused_reason='card_removed' WHERE card_id=$1 AND status <> 'cancelled'`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "card.remove", uid, "")
	})
	if err != nil {
		return err
	}
	if s.CanCallProviders() { // không thì worker làm ở lượt quét kế tiếp
		s.detachCards(ctx, uid)
	}
	return nil
}

// detachCards gỡ ở phía cổng các thẻ đã xoá; lỗi thì một giờ sau thử lại. uid rỗng là mọi thẻ tới hạn.
func (s *Service) detachCards(ctx context.Context, uid string) {
	rows, _ := s.db.Query(store.System(ctx), `UPDATE cards SET detach_at = now() + interval '1 hour' WHERE id IN (
		SELECT id FROM cards WHERE detach_at <= now() AND ($1 = '' OR uid=$1) ORDER BY detach_at LIMIT 20 FOR UPDATE SKIP LOCKED) RETURNING uid`, uid)
	uids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, uid := range uids {
		if err = s.detach(ctx, uid); err != nil {
			s.log.Warn("chưa gỡ được thẻ ở phía cổng, sẽ thử lại", "card", uid, "err", err)
		}
	}
	if err != nil && len(uids) == 0 && ctx.Err() == nil {
		s.log.Error("tìm thẻ cần gỡ lỗi", "err", err)
	}
}

func (s *Service) detach(ctx context.Context, uid string) error {
	ctx, err := s.owned(ctx, "cards", "uid", uid)
	if err != nil {
		return err
	}
	k, err := scanCard(s.db.QueryRow(ctx, cardSelect+`WHERE k.uid=$1`, uid))
	if err != nil {
		return err
	}
	ch, err := s.channel(ctx, `id=$1`, k.channelID)
	if err != nil {
		return err
	}
	v, cfg, err := s.vault(ctx, ch)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	if err := v.RemoveCard(ctx, cfg, k.ref); err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE cards SET detach_at=NULL, customer_id='', method_id='' WHERE id=$1`, k.ID)
	return err
}
