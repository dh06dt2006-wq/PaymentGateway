package payment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// linkPrefix dành riêng cho request_id của thanh toán sinh từ link.
const linkPrefix = "link:"

// Link là trang thanh toán dùng được ngay, không cần viết code: gửi qua tin nhắn, in mã QR.
type Link struct {
	ID, MerchantID        int64
	UID, Title            string
	Amount                int64 // 0: khách tự nhập
	Currency              string
	AccountRef, RefLabel  string
	Credit, Once, Enabled bool
	ExpiresAt             *time.Time
	CreatedBy             string
	CreatedAt             time.Time
	MerchantName          string
	Paid, PaidAmount      int64 // số lần và tổng tiền đã trả
	URL                   string
}

// Open cho biết link còn nhận tiền không. Link dùng một lần đóng khi đã có người trả.
func (l Link) Open() bool {
	return l.Enabled && (l.ExpiresAt == nil || time.Now().Before(*l.ExpiresAt)) && !(l.Once && l.Paid > 0)
}

const linkSelect = `SELECT l.id, l.merchant_id, l.uid, l.title, l.amount, l.currency, l.account_ref, l.ref_label, l.credit, l.once, l.enabled, l.expires_at,
	l.created_by, l.created_at, m.name, s.n, s.total FROM payment_links l JOIN merchants m ON m.id = l.merchant_id
	CROSS JOIN LATERAL (SELECT count(*) AS n, coalesce(sum(t.paid_amount),0)::bigint AS total FROM payments p
		LEFT JOIN transactions t ON t.id = p.paid_transaction_id WHERE p.link_id = l.id AND p.status = 'paid') s `

func (s *Service) scanLink(row pgx.Row) (l Link, err error) {
	err = row.Scan(&l.ID, &l.MerchantID, &l.UID, &l.Title, &l.Amount, &l.Currency, &l.AccountRef, &l.RefLabel, &l.Credit, &l.Once, &l.Enabled, &l.ExpiresAt,
		&l.CreatedBy, &l.CreatedAt, &l.MerchantName, &l.Paid, &l.PaidAmount)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, errf(CodeNotFound, "không có link này")
	}
	l.URL = s.publicURL + "/l/" + l.UID
	return l, err
}

type NewLink struct {
	Title, Currency      string
	Amount               int64
	AccountRef, RefLabel string
	Credit, Once         bool
	ValidFor             time.Duration // 0: không hết hạn
}

func (s *Service) CreateLink(ctx context.Context, by audit.Actor, merchantID int64, n NewLink) (Link, error) {
	n.Title, n.AccountRef, n.RefLabel = strings.TrimSpace(n.Title), strings.TrimSpace(n.AccountRef), strings.TrimSpace(n.RefLabel)
	if err := errors.Join(checkText("nội dung", n.Title, 200, true), checkText("mã khách hoặc mã đơn", n.AccountRef, 100, false), checkText("câu hỏi", n.RefLabel, 60, false)); err != nil {
		return Link{}, errf(CodeInvalid, "%s", err.Error())
	}
	switch _, known := decimals[n.Currency]; {
	case !known:
		return Link{}, errf(CodeInvalid, "tiền tệ không hỗ trợ")
	case n.Amount < 0 || n.Amount > maxAmount:
		return Link{}, errf(CodeInvalid, "số tiền không hợp lệ")
	case n.AccountRef != "" && n.RefLabel != "":
		return Link{}, errf(CodeInvalid, "chỉ chọn một: gắn sẵn mã, hoặc hỏi khách")
	case n.Once && (n.Amount == 0 || n.RefLabel != ""):
		return Link{}, errf(CodeInvalid, "link dùng một lần cần số tiền cố định và không hỏi khách; hãy gắn sẵn mã nếu cần")
	case n.Credit && n.AccountRef == "" && n.RefLabel == "":
		return Link{}, errf(CodeInvalid, "đổi ra credit thì phải biết cộng cho ai: gắn sẵn mã khách hoặc hỏi khách")
	case n.ValidFor < 0:
		return Link{}, errf(CodeInvalid, "hạn dùng không hợp lệ")
	}
	if n.Amount > 0 {
		if _, err := s.payable(ctx, merchantID, n.Amount, n.Currency, ""); err != nil {
			return Link{}, err
		}
		if n.Credit {
			if _, _, err := s.QuoteCredit(ctx, merchantID, n.Amount, n.Currency); err != nil {
				return Link{}, err
			}
		}
	}
	var expires *time.Time
	if n.ValidFor > 0 {
		t := time.Now().Add(n.ValidFor)
		expires = &t
	}
	uid := "link_" + rand.Text()
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO payment_links (merchant_id, uid, title, amount, currency, account_ref, ref_label, credit, once, expires_at, created_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, merchantID, uid, n.Title, n.Amount, n.Currency, n.AccountRef, n.RefLabel, n.Credit, n.Once, expires, by.Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "link.create", uid, n.Title)
	})
	if err != nil {
		return Link{}, err
	}
	return s.GetLink(ctx, merchantID, uid)
}

func (s *Service) GetLink(ctx context.Context, merchantID int64, uid string) (Link, error) {
	return s.scanLink(s.db.QueryRow(ctx, linkSelect+`WHERE l.merchant_id=$1 AND l.uid=$2`, merchantID, uid))
}

func (s *Service) ListLinks(ctx context.Context, merchantID int64) ([]Link, error) {
	rows, err := s.db.Query(ctx, linkSelect+`WHERE l.merchant_id=$1 ORDER BY l.id DESC LIMIT 100`, merchantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Link, error) { return s.scanLink(r) })
}

func (s *Service) SetLinkEnabled(ctx context.Context, by audit.Actor, merchantID int64, uid string, on bool) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE payment_links SET enabled=$3 WHERE merchant_id=$1 AND uid=$2`, merchantID, uid, on)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errf(CodeNotFound, "không có link này")
		}
		return audit.Write(ctx, tx, by, merchantID, "link.enabled", uid, strconv.FormatBool(on))
	})
}

// PublicLink cho trang khách mở. Ai có đường dẫn đều xem được.
func (s *Service) PublicLink(ctx context.Context, uid string) (Link, error) {
	ctx, err := s.owned(ctx, "payment_links", "uid", uid)
	if err != nil {
		return Link{}, err
	}
	return s.scanLink(s.db.QueryRow(ctx, linkSelect+`WHERE l.uid=$1 AND m.enabled`, uid))
}

// OpenLink tạo thanh toán cho người vừa bấm trên trang link và trả mã thanh toán đó.
// Link dùng một lần luôn dẫn về cùng một thanh toán, để hai người mở cùng lúc không trả hai lần.
func (s *Service) OpenLink(ctx context.Context, uid string, amount int64, ref string) (string, error) {
	l, err := s.PublicLink(ctx, uid)
	if err != nil {
		return "", err
	}
	ctx = store.Merchant(ctx, l.MerchantID)
	if !l.Open() {
		return "", errf(CodeDisabled, "link này không còn nhận thanh toán")
	}
	r := PaymentRequest{RequestID: linkPrefix + l.UID + ":" + rand.Text()[:16], Amount: l.Amount, Currency: l.Currency, AccountRef: l.AccountRef, Description: l.Title, linkID: l.ID}
	if l.Amount == 0 {
		r.Amount = amount
	}
	if l.RefLabel != "" {
		if r.AccountRef = strings.TrimSpace(ref); r.AccountRef == "" {
			return "", errf(CodeInvalid, "hãy nhập: %s", l.RefLabel)
		}
	}
	if l.Credit {
		r.Credit = &CreditRequest{}
	}
	if l.Once {
		var n int
		var current string
		// Còn hạn, đang chờ cổng xác nhận hoặc chờ người duyệt thì dùng lại; đã hỏng hẳn mới tạo khoản mới.
		if err := s.db.QueryRow(ctx, `SELECT count(*), coalesce(max(p.uid) FILTER (WHERE p.status = 'review' OR (p.status = 'pending' AND (p.expires_at > now()
			OR EXISTS (SELECT 1 FROM transactions t WHERE t.payment_id = p.id AND t.status = 'pending')))),'') FROM payments p WHERE p.link_id=$1`, l.ID).Scan(&n, &current); err != nil {
			return "", err
		}
		if current != "" {
			return current, nil
		}
		r.RequestID, r.ExpiresIn = fmt.Sprintf("%s%s:%d", linkPrefix, l.UID, n+1), int64(maxExpiry/time.Second)
	}
	p, _, err := s.CreatePayment(ctx, Caller{MerchantID: l.MerchantID}, r)
	return p.UID, err
}

var (
	wholeMoney = regexp.MustCompile(`^(\d{1,15}|\d{1,3}([., ]\d{3}){1,4})$`)
	centMoney  = regexp.MustCompile(`^(\d{1,12})(?:[.,](\d{1,2}))?$`)
)

// ParseMoney đọc số tiền người dùng gõ ra đơn vị nhỏ nhất: "100.000" VND, "12,5" USD.
func ParseMoney(text, currency string) (int64, error) {
	text = strings.TrimSpace(text)
	digits := ""
	if d := decimals[currency]; d == 0 {
		if wholeMoney.MatchString(text) {
			digits = strings.NewReplacer(".", "", ",", "", " ", "").Replace(text)
		}
	} else if m := centMoney.FindStringSubmatch(text); m != nil {
		digits = m[1] + (m[2] + "00")[:d]
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 {
		return 0, errf(CodeInvalid, "số tiền không hợp lệ")
	}
	return n, nil
}
