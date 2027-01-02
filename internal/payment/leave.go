package payment

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Rời đi: tải toàn bộ dữ liệu, rồi đóng cửa hàng và xoá key cổng.

// CloseAfter là thời gian đổi ý trước khi dữ liệu bị xoá.
const CloseAfter = 7 * 24 * time.Hour

// exported là các cột giao cho merchant, theo từng bảng. Liệt kê từng cột để cột thêm sau này không tự lọt ra; bài thử
// bắt mọi cột phải nằm ở đây hoặc ở withheld.
var exported = []struct{ table, columns string }{
	{"channels", "id, code, provider, name, currency, enabled, min_amount, max_amount, settings, created_at, updated_at"},
	{"payments", "id, uid, request_id, account_ref, amount, currency, description, return_url, channel, flow, status, failure_reason, paid_transaction_id, paid_at, duplicate_amount, duplicate_resolved_at, credit_amount, credit_unit, credit_rule_id, credit_acked_at, credit_returned, card_id, autopay_id, link_id, connection_id, api_key_id, expires_at, anonymized_at, created_at"},
	{"transactions", "id, payment_id, channel_id, ref, request_id, account_ref, amount, paid_amount, currency, paid_currency, description, return_url, status, failure_reason, provider_order_id, provider_txn_id, card_id, autopay_id, api_key_id, last_checked_at, expires_at, paid_at, created_at, updated_at"},
	{"refunds", "id, payment_id, transaction_id, ref, request_id, amount, currency, reason, note, origin, status, failure_reason, provider_refund_id, credit_change, api_key_id, created_by, created_at, sent_at, finished_at"},
	{"disputes", "id, payment_id, transaction_id, provider_dispute_id, status, amount, currency, reason, respond_by, credit_change, created_at, updated_at"},
	{"cards", "id, channel_id, uid, account_ref, status, customer_id, method_id, brand, last4, exp_month, exp_year, return_url, created_at, updated_at"},
	{"autopays", "id, card_id, uid, request_id, account_ref, currency, type, amount, threshold, every, start_at, max_per_day, status, paused_reason, failures, next_run_at, seq, credit, api_key_id, created_at"},
	{"payment_links", "id, uid, title, amount, currency, account_ref, ref_label, credit, once, enabled, expires_at, created_by, created_at"},
	{"credit_rules", "id, uid, currency, unit, config, active, created_at"},
	{"connections", "id, site, name, platform, webhook_url, created_by, connected_at, disconnected_at"},
	{"api_keys", "id, name, key_id, scopes, allowed_ips, daily_limits, refund_limits, connection_id, expires_at, last_used_at, created_at, revoked_at"},
	{"recon_runs", "id, channel_id, source, trigger, status, period_from, period_to, file_name, matched, skipped, local_amount, provider_amount, error, created_by, created_at, finished_at"},
	{"recon_items", "id, run_id, transaction_id, kind, line, ref, provider_ref, local_status, local_amount, provider_status, provider_amount, note, resolved_at, resolved_by, resolved_note"},
	{"invoices", "id, plan_id, months, price, currency, payment_id, created_by, created_at, paid_at, paid_until"},
	{"incidents", "id, kind, subject, detail, started_at, seen_at, ended_at"},
	{"support_grants", "id, role, granted_by, created_at, expires_at, revoked_at"},
	{"key_opens", "id, process, created_at"},
	{"audit_logs", "id, actor, action, target, detail, created_at"},
	{"wallets", "id, account_ref, currency, balance, updated_at"},
	{"ledger_entries", "id, wallet_id, transaction_id, debit_id, refund_id, amount, balance_after, created_at"},
	{"wallet_debits", "id, request_id, account_ref, currency, amount, refunded_amount, description, api_key_id, created_at"},
	{"debit_refunds", "id, debit_id, request_id, amount, description, api_key_id, created_at"},
}

// withheld là phần không giao ra, kèm lý do. Khoá là tên bảng, hoặc bảng.cột.
var withheld = map[string]string{
	"abuse_reports":                  "lời báo của khách gửi cho người vận hành, không phải dữ liệu của cửa hàng",
	"connect_codes":                  "mã dùng một lần, hết hạn sau vài phút",
	"merchant_keys":                  "khoá mã hoá",
	"merchant_users":                 "xuất riêng trong members.ndjson",
	"outbox":                         "tin webhook, nội dung trùng với payments và transactions",
	"channels.uid":                   "phần bí mật trong địa chỉ webhook",
	"channels.secrets":               "key của cổng; lấy ở trang của cổng",
	"api_keys.key_hash":              "dấu vết của API key",
	"api_keys.sign_secret":           "khoá ký",
	"connections.webhook_secret":     "khoá ký",
	"payments.request_hash":          "dùng nội bộ để nhận ra yêu cầu gửi lại",
	"transactions.pay_url":           "trang trả tiền tạm thời của cổng",
	"transactions.qr_data":           "mã QR tạm thời của cổng",
	"transactions.sync_requested_at": "trạng thái xử lý nội bộ",
	"refunds.next_check_at":          "trạng thái xử lý nội bộ",
	"disputes.seen_at":               "trạng thái xử lý nội bộ",
	"cards.setup_url":                "trang lưu thẻ tạm thời của cổng",
	"cards.session_id":               "phiên lưu thẻ tạm thời của cổng",
	"cards.detach_at":                "trạng thái xử lý nội bộ",
	"autopays.running":               "trạng thái xử lý nội bộ",
	"autopays.check_at":              "trạng thái xử lý nội bộ",
	"recon_runs.file_data":           "file chính cửa hàng đã tải lên",
	"recon_runs.heartbeat_at":        "trạng thái xử lý nội bộ",
	"incidents.mailed":               "trạng thái xử lý nội bộ",
	"key_opens.key_id":               "mã nội bộ của khoá mã hoá",
	"audit_logs.user_id":             "mã nội bộ của tài khoản",
}

const exportReadme = `Toàn bộ dữ liệu của cửa hàng %s, xuất lúc %s (giờ Việt Nam).

Mỗi file .ndjson là một bảng, mỗi dòng là một bản ghi JSON. Mã "id" dùng để nối các bảng với nhau, ví dụ
transactions.payment_id là payments.id. Số tiền tính bằng đơn vị nhỏ nhất: đồng với VND, cent với USD.

Không có trong file này: key của cổng, API key, khoá ký webhook và mật khẩu. Key của cổng lấy lại ở trang của cổng.
cards.customer_id và cards.method_id là mã thẻ ở cổng, chỉ dùng được cùng key cổng của bạn.
File này có dữ liệu cá nhân của khách. Hãy cất ở nơi an toàn.
`

// Export ghi file ZIP chứa mọi dữ liệu của merchant, lấy tại cùng một thời điểm. alive được gọi sau mỗi lô để nơi gọi gia
// hạn kết nối.
func (s *Service) Export(ctx context.Context, by audit.Actor, merchantID int64, w io.Writer, alive func()) error {
	var code string
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT code FROM merchants WHERE id=$1`, merchantID).Scan(&code); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.export", code, "")
	}); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		z := zip.NewWriter(w)
		f, err := z.Create("DOC-TRUOC.txt")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(f, exportReadme, code, time.Now().In(vnTime).Format("02/01/2006 15:04")); err != nil {
			return err
		}
		dump := func(name, query string) error {
			f, err := z.Create(name + ".ndjson")
			if err != nil {
				return err
			}
			rows, _ := tx.Query(ctx, `SELECT row_to_json(x)::text FROM (`+query+`) x`, merchantID)
			var line string
			n := 0
			_, err = pgx.ForEachRow(rows, []any{&line}, func() error {
				if n++; n%1000 == 0 {
					alive()
				}
				_, err := io.WriteString(f, line+"\n")
				return err
			})
			return err
		}
		if err := dump("merchant", `SELECT code, name, website, webhook_url, return_origins, embed_enabled, wallet_enabled, retention_days, created_at, approved_at, plan_until, terms_url, terms_accepted_at FROM merchants WHERE id=$1`); err != nil {
			return err
		}
		if err := dump("members", `SELECT u.email, mu.role FROM merchant_users mu JOIN admin_users u ON u.id=mu.user_id WHERE mu.merchant_id=$1 ORDER BY u.email`); err != nil {
			return err
		}
		for _, t := range exported {
			if err := dump(t.table, `SELECT `+t.columns+` FROM `+t.table+` WHERE merchant_id=$1 ORDER BY id`); err != nil {
				return err
			}
		}
		return z.Close()
	})
}

// Closing là tình trạng đóng cửa hàng.
type Closing struct {
	At       *time.Time // lúc dữ liệu sẽ bị xoá; nil là không đóng
	Disputes int        // khiếu nại còn mở, sau khi đóng phải theo ở trang của cổng
	Left     []string   // việc phải xong trước khi xoá được
}

func (s *Service) Closing(ctx context.Context, merchantID int64) (c Closing, err error) {
	if err := s.db.QueryRow(ctx, `SELECT closing_at, (SELECT count(*) FROM disputes WHERE merchant_id=$1 AND status IN ('inquiry','open')) FROM merchants WHERE id=$1`, merchantID).Scan(&c.At, &c.Disputes); err != nil {
		return c, err
	}
	c.Left, err = unfinished(ctx, s.db, merchantID)
	return c, err
}

// unfinished liệt kê việc còn cần tới key cổng. Xoá key lúc này là có thể mất dấu một khoản tiền.
func unfinished(ctx context.Context, q querier, merchantID int64) ([]string, error) {
	var pending, review, refunds, cards, recon int
	if err := q.QueryRow(ctx, `SELECT (SELECT count(*) FROM payments WHERE merchant_id=$1 AND status='pending') + (SELECT count(*) FROM transactions WHERE merchant_id=$1 AND status='pending' AND payment_id IS NULL),
		(SELECT count(*) FROM transactions WHERE merchant_id=$1 AND status='review'), (SELECT count(*) FROM refunds WHERE merchant_id=$1 AND status='pending'),
		(SELECT count(*) FROM cards WHERE merchant_id=$1 AND detach_at IS NOT NULL AND updated_at > now() - interval '7 days'), (SELECT count(*) FROM recon_runs WHERE merchant_id=$1 AND status IN ('queued','running'))`, merchantID).
		Scan(&pending, &review, &refunds, &cards, &recon); err != nil {
		return nil, err
	}
	var left []string
	for _, v := range []struct {
		n    int
		what string
	}{{pending, "khoản đang chờ khách trả"}, {review, "giao dịch lệch tiền chờ bạn duyệt"}, {refunds, "lần hoàn tiền chưa có kết quả"}, {cards, "thẻ đang được gỡ ở phía cổng"}, {recon, "lần đối soát đang chạy"}} {
		if v.n > 0 {
			left = append(left, fmt.Sprintf("%d %s", v.n, v.what))
		}
	}
	return left, nil
}

// Close ngừng nhận tiền ngay và hẹn xoá dữ liệu. Trong thời gian chờ vẫn vào được, hoàn tiền được và đổi ý được.
func (s *Service) Close(ctx context.Context, by audit.Actor, merchantID int64, confirm string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		var enabled bool
		var at *time.Time
		if err := tx.QueryRow(ctx, `SELECT code, enabled, closing_at FROM merchants WHERE id=$1 FOR UPDATE`, merchantID).Scan(&code, &enabled, &at); err != nil {
			return err
		}
		switch {
		case strings.TrimSpace(confirm) != code:
			return errf(CodeInvalid, "mã cửa hàng gõ lại không khớp")
		case code == s.billing:
			return errf(CodeInvalid, "merchant này đang nhận phí dùng app, hãy đổi BILLING_MERCHANT trước")
		case !enabled: // không để cửa hàng bị khoá vì lừa đảo tự xoá dấu vết
			return errf(CodeInvalid, "cửa hàng đang bị khoá nên không tự đóng được, hãy liên hệ người vận hành")
		case at != nil:
			return errf(CodeInvalid, "cửa hàng đang chờ đóng rồi")
		}
		when := time.Now().Add(CloseAfter)
		if _, err := tx.Exec(ctx, `UPDATE merchants SET closing_at=$2, close_warned=false WHERE id=$1`, merchantID, when); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.close", code, "xoá dữ liệu từ "+when.In(vnTime).Format("02/01/2006 15:04"))
	})
}

// CancelClose là đổi ý trước khi dữ liệu bị xoá.
func (s *Service) CancelClose(ctx context.Context, by audit.Actor, merchantID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		err := tx.QueryRow(ctx, `UPDATE merchants SET closing_at=NULL WHERE id=$1 AND closing_at IS NOT NULL AND closed_at IS NULL RETURNING code`, merchantID).Scan(&code)
		if errors.Is(err, pgx.ErrNoRows) {
			return errf(CodeInvalid, "cửa hàng không chờ đóng")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "merchant.close_cancel", code, "")
	})
}

// notClosing chặn việc mới của merchant đang hoặc đã đóng.
func notClosing(ctx context.Context, q querier, merchantID int64) error {
	var closing bool
	if err := q.QueryRow(ctx, `SELECT closing_at IS NOT NULL FROM merchants WHERE id=$1`, merchantID).Scan(&closing); err != nil {
		return err
	}
	if closing {
		return errf(CodeClosing, "cửa hàng đang đóng nên không nhận khoản mới")
	}
	return nil
}

// RunClosing xoá dữ liệu của các merchant đã tới hạn. Merchant còn việc dở thì để lần sau và báo một lần.
func (s *Service) RunClosing(ctx context.Context) error {
	rows, _ := s.db.Query(store.System(ctx), `SELECT id FROM merchants WHERE closing_at <= now() AND closed_at IS NULL AND enabled ORDER BY closing_at`)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	for _, id := range ids {
		if err := s.finishClosing(store.Merchant(ctx, id), id); err != nil {
			s.log.Error("đóng cửa hàng lỗi, sẽ thử lại", "merchant", id, "err", err)
		}
	}
	return err
}

var system = audit.Actor{Name: "hệ thống"}

func (s *Service) finishClosing(ctx context.Context, id int64) error {
	// Gỡ thẻ ở phía cổng trước, vì xoá key rồi thì không gỡ được nữa.
	rows, _ := s.db.Query(ctx, `SELECT uid FROM cards WHERE merchant_id=$1 AND status <> 'removed' ORDER BY id`, id)
	cards, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, uid := range cards {
		if err := s.RemoveCard(ctx, system, id, uid); err != nil && !IsCode(err, CodeNotFound) {
			return err
		}
	}
	// Nhìn cả hệ thống: trong phạm vi một merchant thì không thấy thành viên còn ở merchant khác, và sẽ xoá nhầm tài khoản.
	ctx = store.System(ctx)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var code string
		var warned, reported bool
		err := tx.QueryRow(ctx, `SELECT code, close_warned, EXISTS (SELECT 1 FROM abuse_reports WHERE merchant_id=$1) FROM merchants WHERE id=$1 AND closing_at <= now() AND closed_at IS NULL AND enabled FOR UPDATE`, id).Scan(&code, &warned, &reported)
		if errors.Is(err, pgx.ErrNoRows) { // vừa đổi ý, hoặc bản khác vừa làm xong
			return nil
		}
		if err != nil {
			return err
		}
		left, err := unfinished(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			if warned {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE merchants SET close_warned=true WHERE id=$1`, id); err != nil {
				return err
			}
			return audit.Write(ctx, tx, system, id, "merchant.close_waiting", code+": còn "+strings.Join(left, ", "), "")
		}
		if err := audit.Write(ctx, tx, system, id, "merchant.closed", code, ""); err != nil { // trước khi gỡ thành viên, để họ còn nhận được thư
			return err
		}
		for _, q := range wipe {
			if _, err := tx.Exec(ctx, q, id); err != nil {
				return err
			}
		}
		return account.RemoveAll(ctx, tx, id, reported)
	})
}

// wipe xoá mọi khoá và dữ liệu cá nhân. Số tiền, trạng thái và mã giao dịch ở lại vì người vận hành còn phải giải trình.
// Địa chỉ webhook đổi luôn, nên tin tới sau không bị kiểm chữ ký bằng khoá rỗng.
var wipe = []string{
	`UPDATE channels SET secrets='{}', settings='{}', enabled=false, uid='` + closedUID + `' || id WHERE merchant_id=$1`,
	`UPDATE webhook_events SET payload='' WHERE channel_id IN (SELECT id FROM channels WHERE merchant_id=$1)`,
	`UPDATE api_keys SET revoked_at=coalesce(revoked_at, now()), key_id=NULL, sign_secret=NULL, allowed_ips='{}' WHERE merchant_id=$1`,
	`UPDATE connections SET webhook_secret='', webhook_url='', disconnected_at=coalesce(disconnected_at, now()) WHERE merchant_id=$1`,
	`DELETE FROM connect_codes WHERE merchant_id=$1`,
	`DELETE FROM merchant_keys WHERE merchant_id=$1`,
	`DELETE FROM outbox WHERE merchant_id=$1`,
	`UPDATE support_grants SET revoked_at=coalesce(revoked_at, now()) WHERE merchant_id=$1`,
	`UPDATE autopays SET status='cancelled', account_ref='' WHERE merchant_id=$1`,
	`UPDATE cards SET customer_id='', method_id='', session_id='', account_ref='', brand='', last4='', return_url='', setup_url='', detach_at=NULL WHERE merchant_id=$1`,
	`UPDATE payment_links SET enabled=false, account_ref='' WHERE merchant_id=$1`,
	`UPDATE transactions SET account_ref='', description='', return_url='', pay_url='', qr_data='', sync_requested_at=NULL WHERE merchant_id=$1`,
	`UPDATE payments SET account_ref='', description='', return_url='', anonymized_at=coalesce(anonymized_at, now()) WHERE merchant_id=$1`,
	`UPDATE refunds SET reason='', note='' WHERE merchant_id=$1`,
	`UPDATE wallet_debits SET account_ref='', description='' WHERE merchant_id=$1`,
	`UPDATE debit_refunds SET description='' WHERE merchant_id=$1`,
	`UPDATE wallets SET account_ref='#' || id WHERE merchant_id=$1`,
	`UPDATE recon_runs SET file_data=NULL, file_name='' WHERE merchant_id=$1`,
	`UPDATE merchants SET closed_at=now(), enabled=false, webhook_url='', webhook_secret='', webhook_secret_old='', webhook_secret_old_until=NULL, return_origins='{}', embed_enabled=false, review_note='' WHERE id=$1`,
}
