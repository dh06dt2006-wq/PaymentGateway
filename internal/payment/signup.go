package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

// NewShop là merchant do người lạ tự mở.
type NewShop struct{ Name, Website, TermsURL string }

// CheckShop kiểm tra tên và website trước khi gửi email xác minh. Trả địa chỉ gọn của website.
func CheckShop(name, website string) (origin string, err error) {
	if err := checkText("tên cửa hàng", name, 80, true); err != nil {
		return "", err
	}
	u, err := url.Parse(strings.TrimSpace(website))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !strings.Contains(u.Host, ".") || len(u.Host) > 200 || !plainHost.MatchString(strings.ToLower(u.Host)) {
		return "", errf(CodeInvalid, "website phải có dạng https://tenmien.vn; tên miền tiếng Việt viết ở dạng xn--")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// shopCode đặt mã merchant từ tên: bỏ dấu, thêm đuôi ngẫu nhiên để không trùng và không đoán được.
func shopCode(name string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(name)) {
		switch {
		case r == 'đ':
			r = 'd'
		case unicode.Is(unicode.Mn, r):
			continue
		case r < '0' || r > '9' && r < 'a' || r > 'z':
			r = '-'
		}
		if r != '-' || b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteRune(r)
		}
		if b.Len() == 30 {
			break
		}
	}
	return strings.Trim(strings.Trim(b.String(), "-")+"-"+strings.ToLower(rand.Text()[:6]), "-")
}

// OpenShop tạo merchant chưa duyệt trong transaction có sẵn. Website khai lúc đăng ký cũng là tên miền quay về đầu tiên.
func OpenShop(ctx context.Context, tx pgx.Tx, by audit.Actor, n NewShop) (id int64, code string, err error) {
	origin, err := CheckShop(n.Name, n.Website)
	if err != nil {
		return 0, "", err
	}
	code = shopCode(n.Name)
	if id, err = CreateMerchantTx(ctx, tx, by, code, strings.TrimSpace(n.Name)); err != nil {
		return 0, "", err
	}
	_, err = tx.Exec(ctx, `UPDATE merchants SET approved_at=NULL, plan_id=(SELECT id FROM plans WHERE code=$2), website=$3, return_origins=ARRAY[$3], terms_url=$4, terms_accepted_at=now() WHERE id=$1`,
		id, PlanFree, origin, n.TermsURL)
	return id, code, err
}

// holdReports: merchant chưa duyệt bị chừng này người khác nhau báo lừa đảo thì bị khoá cho tới khi có người xem.
const holdReports = 3

// ReportAbuse ghi lời báo của người đang được yêu cầu trả tiền. Chỉ nhận với merchant chưa duyệt, mỗi khoản một lần.
func (s *Service) ReportAbuse(ctx context.Context, uid, ip, note string) error {
	ctx, err := s.owned(ctx, "payments", "uid", uid)
	if err != nil {
		return err
	}
	if note = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(note, "\x00", ""), "")); len([]rune(note)) > 500 {
		note = string([]rune(note)[:500])
	}
	reporter := sha256.Sum256([]byte("báo cáo:" + account.Network(ip)))
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int64
		var code, name string
		var enabled bool
		err := tx.QueryRow(ctx, `SELECT m.id, m.code, m.name, m.enabled FROM merchants m JOIN payments p ON p.merchant_id=m.id WHERE p.uid=$1 AND m.approved_at IS NULL FOR NO KEY UPDATE OF m`, uid).Scan(&id, &code, &name, &enabled)
		if err == pgx.ErrNoRows {
			return errf(CodeNotFound, "không tìm thấy")
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO abuse_reports (merchant_id, payment_id, reporter, note) SELECT $1, id, $3, $4 FROM payments WHERE uid=$2 ON CONFLICT (payment_id) DO NOTHING`, id, uid, reporter[:], note)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		var people int
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT reporter) FROM abuse_reports WHERE merchant_id=$1 AND created_at > now() - interval '30 days'`, id).Scan(&people); err != nil {
			return err
		}
		subject := "Cửa hàng bị báo lừa đảo: " + name
		if people >= holdReports && enabled {
			subject = "Đã tự khoá cửa hàng bị báo lừa đảo: " + name
			if _, err := tx.Exec(ctx, `UPDATE merchants SET enabled=false WHERE id=$1`, id); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Actor{Name: "hệ thống"}, id, "merchant.hold", code, "bị nhiều khách báo lừa đảo"); err != nil {
				return err
			}
		}
		return mailOperators(ctx, tx, subject, "Mã: "+code+"\nThanh toán: "+uid+"\n\n"+note+"\n\nXem ở trang quản trị, mục Merchant.")
	})
}

// AbuseReport là một lời báo của khách.
type AbuseReport struct {
	PaymentUID, Note string
	CreatedAt        time.Time
}

func (s *Service) AbuseReports(ctx context.Context, merchantID int64) ([]AbuseReport, error) {
	rows, _ := s.db.Query(ctx, `SELECT p.uid, a.note, a.created_at FROM abuse_reports a JOIN payments p ON p.id=a.payment_id WHERE a.merchant_id=$1 ORDER BY a.id DESC LIMIT 50`, merchantID)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AbuseReport])
}
