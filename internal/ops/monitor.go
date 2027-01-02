package ops

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	keyWorker = "worker_seen"
	keyNotice = "status_notice"

	watchEvery  = time.Minute
	workerGone  = 5 * time.Minute  // tiến trình nền im lặng lâu hơn thế này là đã dừng
	calmAfter   = 10 * time.Minute // không thấy lại trong ngần này thì coi như hết, để lỗi chập chờn không thành nhiều sự cố
	mailAgain   = 6 * time.Hour    // cùng một chuyện không báo email dày hơn thế này
	keepHistory = 90 * 24 * time.Hour
)

const (
	KindWorker   = "worker"
	KindHooks    = "webhooks"
	KindProvider = "provider"
	KindBackup   = "backup"
	KindMail     = "mail"
	KindSite     = "site"    // website của merchant không nhận được tin
	KindChannel  = "channel" // cổng từ chối mọi yêu cầu của một kênh
)

var titles = map[string]string{
	KindWorker: "Tác vụ nền bị dừng", KindHooks: "Gửi webhook bị chậm", KindProvider: "Không gọi được cổng", KindBackup: "Sao lưu đã ngừng", KindMail: "Không gửi được email",
	KindSite: "Website không nhận được tin", KindChannel: "Kênh thanh toán đang lỗi",
}

// Title là tên sự cố cho người đọc.
func Title(kind, subject string) string {
	if kind == KindProvider {
		return titles[kind] + " " + ProviderName(subject)
	}
	if subject == "" {
		return titles[kind]
	}
	return titles[kind] + ": " + subject
}

// ProviderName là tên cổng khách quen thấy.
func ProviderName(code string) string {
	if n := map[string]string{"vnpay": "VNPAY", "momo": "MoMo", "zalopay": "ZaloPay", "payos": "payOS", "sepay": "SePay", "paypal": "PayPal", "stripe": "Stripe", "mock": "giả lập"}[code]; n != "" {
		return n
	}
	return code
}

type Incident struct {
	ID                    int64
	Kind, Subject, Detail string
	StartedAt             time.Time
	EndedAt               *time.Time
}

func (i Incident) Title() string { return Title(i.Kind, i.Subject) }

type finding struct {
	MerchantID            int64
	Kind, Subject, Detail string
}

// Watch chạy bộ giám sát cho tới khi ctx bị huỷ.
func Watch(ctx context.Context, db *pgxpool.Pool, log *slog.Logger) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		if err := Tick(ctx, db, log); err != nil && ctx.Err() == nil {
			log.Error("bộ giám sát lỗi", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick xem hệ thống một lượt, mở sự cố mới và đóng sự cố đã hết. Nhiều bản cùng chạy thì một bản làm.
func Tick(ctx context.Context, db *pgxpool.Pool, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(store.System(ctx), 30*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var mine bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('pgw.watch'))`).Scan(&mine); err != nil || !mine {
			return err
		}
		if err := heartbeat(ctx, tx, log); err != nil {
			return err
		}
		found, err := look(ctx, tx)
		if err != nil {
			return err
		}
		for _, f := range found {
			var id int64
			var fresh, quiet bool
			if err := tx.QueryRow(ctx, `INSERT INTO incidents (merchant_id, kind, subject, detail) VALUES (nullif($1::bigint,0),$2,$3,$4)
				ON CONFLICT (merchant_id, kind, subject) WHERE ended_at IS NULL DO UPDATE SET seen_at=now(), detail=excluded.detail
				RETURNING id, xmax = 0, EXISTS (SELECT 1 FROM incidents o WHERE o.merchant_id IS NOT DISTINCT FROM nullif($1::bigint,0) AND o.kind=$2 AND o.subject=$3 AND o.mailed AND o.started_at > now()-make_interval(secs => $5))`,
				f.MerchantID, f.Kind, f.Subject, f.Detail, mailAgain.Seconds()).Scan(&id, &fresh, &quiet); err != nil {
				return err
			}
			if !fresh {
				continue
			}
			log.Warn("sự cố mới", "kind", f.Kind, "subject", f.Subject, "merchant", f.MerchantID, "detail", f.Detail)
			if quiet || f.Kind == KindMail {
				continue
			}
			if err := alert(ctx, tx, f.MerchantID, Title(f.Kind, f.Subject), f.Detail); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE incidents SET mailed=true WHERE id=$1`, id); err != nil {
				return err
			}
		}
		rows, _ := tx.Query(ctx, `UPDATE incidents SET ended_at=seen_at WHERE ended_at IS NULL AND seen_at < now()-make_interval(secs => $1)
			RETURNING coalesce(merchant_id,0), kind, subject, detail, started_at, ended_at, mailed`, calmAfter.Seconds())
		type closed struct {
			finding
			From, To time.Time
			Mailed   bool
		}
		over, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c closed, err error) {
			err = r.Scan(&c.MerchantID, &c.Kind, &c.Subject, &c.Detail, &c.From, &c.To, &c.Mailed)
			return c, err
		})
		if err != nil {
			return err
		}
		for _, c := range over {
			log.Info("sự cố đã hết", "kind", c.Kind, "subject", c.Subject, "merchant", c.MerchantID)
			if c.Mailed {
				if err := alert(ctx, tx, c.MerchantID, "Đã hết: "+Title(c.Kind, c.Subject), fmt.Sprintf("Bắt đầu %s, lần cuối còn thấy %s.", vn(c.From), vn(c.To))); err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM incidents WHERE ended_at < now()-make_interval(secs => $1)`, keepHistory.Seconds())
		return err
	})
}

// heartbeat ghi lúc tiến trình nền còn sống. Nó không tự báo được lúc đang chết, nên khi sống lại thì ghi bù
// quãng vừa mất; trong lúc chết thì trang trạng thái và /metrics thấy mốc này cũ đi.
func heartbeat(ctx context.Context, tx pgx.Tx, log *slog.Logger) error {
	var v string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT value FROM system_state WHERE key=$1), '')`, keyWorker).Scan(&v)
	if err != nil {
		return err
	}
	if last, err := time.Parse(time.RFC3339, v); err == nil && time.Since(last) > workerGone {
		detail := fmt.Sprintf("Tác vụ nền không chạy được từ %s đến %s, do tiến trình bị dừng hoặc mất database. Trong lúc đó webhook không được gửi, giao dịch không được hỏi lại và lịch trừ thẻ không chạy; giờ đang làm bù.", vn(last), vn(time.Now()))
		log.Warn("tiến trình nền vừa chạy lại", "từ", last)
		if _, err := tx.Exec(ctx, `INSERT INTO incidents (kind, detail, started_at, ended_at) VALUES ($1,$2,$3,now())`, KindWorker, detail, last); err != nil {
			return err
		}
		if err := alert(ctx, tx, 0, titles[KindWorker], detail); err != nil {
			return err
		}
	}
	return mark(ctx, tx, keyWorker, time.Now())
}

// look trả mọi chuyện bất thường đang có.
func look(ctx context.Context, tx pgx.Tx) (out []finding, err error) {
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// Webhook tới hạn mà không ai gửi: tiến trình nền quá tải hoặc kẹt.
		{`SELECT 0, $1, '', count(*) || ' tin quá hạn hơn 10 phút chưa ai gửi.' FROM outbox o JOIN merchants m ON m.id=o.merchant_id AND m.enabled AND (o.connection_id IS NOT NULL OR m.webhook_url <> '')
			WHERE o.delivered_at IS NULL AND o.attempts < $2 AND o.next_attempt_at < now()-interval '10 minutes' HAVING count(*) > 0`, []any{KindHooks, notify.MaxAttempts}},
		// Một merchant gặp lỗi mà merchant khác vẫn chạy thì chưa phải lỗi của cổng.
		{`SELECT 0, $1, provider, bad || ' trên ' || total || ' yêu cầu tạo thanh toán trong 15 phút qua không tới được cổng.' FROM (
			SELECT c.provider, count(*) total, count(*) FILTER (WHERE x.bad) bad, count(DISTINCT t.merchant_id) all_m, count(DISTINCT t.merchant_id) FILTER (WHERE x.bad) bad_m
			FROM transactions t JOIN channels c ON c.id=t.channel_id
			CROSS JOIN LATERAL (SELECT t.failure_reason='create_failed' AND EXISTS (SELECT 1 FROM transaction_events e WHERE e.transaction_id=t.id AND e.source='create' AND e.note=$2) bad) x
			WHERE t.created_at > now()-interval '15 minutes' GROUP BY c.provider) s WHERE bad >= 3 AND bad*2 >= total AND bad_m >= least(all_m, 2)`, []any{KindProvider, payment.Unreachable}},
		{`SELECT 0, $1, '', 'Còn ' || count(*) || ' email gửi nhiều lần không được. Kiểm tra SMTP_URL và máy chủ thư.' FROM mails WHERE attempts >= 5 HAVING count(*) > 0`, []any{KindMail}},
		// Gửi hỏng từ lần thứ 5 trở đi: website đã không nhận trong khoảng nửa giờ.
		{`SELECT o.merchant_id, $1, coalesce(min(c.site), regexp_replace(min(m.webhook_url), '^(https?://[^/?#]+).*', '\1')), count(*) || ' tin chưa gửi được. Lỗi gần nhất: ' || (array_agg(o.last_error ORDER BY o.next_attempt_at DESC))[1] || '. Đơn hàng bên đó có thể chưa cập nhật dù khách đã trả tiền.'
			FROM outbox o JOIN merchants m ON m.id=o.merchant_id AND m.enabled LEFT JOIN connections c ON c.id=o.connection_id
			WHERE o.delivered_at IS NULL AND o.attempts >= 5 AND o.last_error <> '' AND o.created_at > now()-interval '3 days' GROUP BY o.merchant_id, o.connection_id`, []any{KindSite}},
		// Ba yêu cầu gần nhất đều bị cổng từ chối: thường do key sai hoặc hết hạn.
		{`SELECT merchant_id, $1, name, 'Ba yêu cầu gần nhất đều không tạo được. Lần cuối: ' || last || '. Khách không trả được qua kênh này; kiểm tra key và trạng thái tài khoản ở cổng.' FROM (
			SELECT c.merchant_id, c.id, c.name, count(*) n, bool_and(r.failed) dead, (array_agg(r.note ORDER BY r.id DESC))[1] last
			FROM channels c JOIN merchants m ON m.id=c.merchant_id AND m.enabled JOIN LATERAL (
				SELECT t.id, t.failure_reason='create_failed' failed, coalesce((SELECT e.note FROM transaction_events e WHERE e.transaction_id=t.id AND e.source='create' LIMIT 1),'') note
				FROM transactions t WHERE t.channel_id=c.id AND t.created_at > now()-interval '1 hour' ORDER BY t.id DESC LIMIT 3) r ON true
			WHERE c.enabled GROUP BY c.id) s WHERE n = 3 AND dead AND last <> $2`, []any{KindChannel, payment.Unreachable}},
	} {
		rows, _ := tx.Query(ctx, q.sql, q.args...)
		fs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[finding])
		if err != nil {
			return nil, err
		}
		out = append(out, fs...)
	}
	var backup *string
	if err := tx.QueryRow(ctx, `SELECT (SELECT value FROM system_state WHERE key=$1)`, keyBackup).Scan(&backup); err != nil {
		return nil, err
	}
	if backup != nil {
		if at, err := time.Parse(time.RFC3339, *backup); err == nil && (State{Backup: &at}).StaleBackup() {
			out = append(out, finding{0, KindBackup, "", "Bản sao lưu gần nhất lúc " + vn(at) + ". Xem lại lịch chạy sao lưu."})
		}
	}
	return out, nil
}

// alert xếp hàng email cho người lo được việc: quản trị của merchant, hoặc quản trị nền tảng.
func alert(ctx context.Context, tx pgx.Tx, merchantID int64, subject, detail string) error {
	_, err := tx.Exec(ctx, `INSERT INTO mails (recipient, subject, body)
		SELECT u.email, $2 || coalesce(' (' || (SELECT name FROM merchants WHERE id=$1) || ')', ''), $3 FROM admin_users u
		WHERE u.enabled AND CASE WHEN $1 = 0 THEN u.is_platform_admin ELSE EXISTS (SELECT 1 FROM merchant_users mu WHERE mu.merchant_id=$1 AND mu.user_id=u.id AND mu.role='admin') END`,
		merchantID, subject, fmt.Sprintf("%s\n\nLúc: %s (giờ Việt Nam)", detail, vn(time.Now())))
	return err
}

// Incidents trả sự cố còn mở rồi tới các sự cố bắt đầu trong khoảng since, mới nhất trước. merchantID 0: của cả hệ thống.
func Incidents(ctx context.Context, db *pgxpool.Pool, merchantID int64, since time.Duration) ([]Incident, error) {
	rows, _ := db.Query(ctx, `SELECT id, kind, subject, detail, started_at, ended_at FROM incidents WHERE merchant_id IS NOT DISTINCT FROM nullif($1::bigint,0)
		AND (ended_at IS NULL OR started_at > now()-make_interval(secs => $2)) ORDER BY ended_at IS NOT NULL, started_at DESC LIMIT 100`, merchantID, since.Seconds())
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Incident])
}

// Part là một phần của dịch vụ trên trang trạng thái.
type Part struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

// Status là những gì ai cũng xem được: không có tên merchant, số lượng hay lý do bên trong.
type Status struct {
	OK      bool       `json:"ok"`
	Notice  string     `json:"notice,omitempty"`
	Parts   []Part     `json:"parts"`
	History []Incident `json:"-"`
}

func PublicStatus(ctx context.Context, db *pgxpool.Pool) (Status, error) {
	ctx = store.System(ctx)
	st := Status{OK: true}
	seen, err := workerSeen(ctx, db)
	if err != nil {
		return st, err
	}
	if st.Notice, err = Notice(ctx, db); err != nil {
		return st, err
	}
	all, err := Incidents(ctx, db, 0, 14*24*time.Hour)
	if err != nil {
		return st, err
	}
	open := map[string]bool{}
	for _, i := range all {
		if i.Kind != KindWorker && i.Kind != KindHooks && i.Kind != KindProvider {
			continue // sao lưu, email: chuyện nội bộ của người vận hành
		}
		if i.EndedAt == nil {
			open[i.Kind+i.Subject] = true
		}
		st.History = append(st.History, i)
	}
	rows, _ := db.Query(ctx, `SELECT DISTINCT provider FROM channels c JOIN merchants m ON m.id=c.merchant_id AND m.enabled WHERE c.enabled ORDER BY 1`)
	providers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return st, err
	}
	st.Parts = []Part{{Name: "Trang thanh toán và API", OK: true}}
	jobs := Part{Name: "Báo kết quả về website", OK: true}
	switch {
	case seen == nil || time.Since(*seen) > workerGone:
		jobs.OK, jobs.Note = false, "Đang tạm dừng. Khách vẫn trả tiền được; kết quả sẽ được gửi bù."
	case open[KindHooks]:
		jobs.OK, jobs.Note = false, "Đang chậm. Kết quả sẽ tới muộn hơn bình thường."
	}
	st.Parts = append(st.Parts, jobs)
	for _, p := range providers {
		part := Part{Name: ProviderName(p), OK: !open[KindProvider+p]}
		if !part.OK {
			part.Note = "Cổng không trả lời nhiều yêu cầu. Hãy mời khách chọn cách trả khác."
		}
		st.Parts = append(st.Parts, part)
	}
	for _, p := range st.Parts {
		st.OK = st.OK && p.OK
	}
	return st, nil
}

func workerSeen(ctx context.Context, db *pgxpool.Pool) (*time.Time, error) {
	var v string
	if err := db.QueryRow(ctx, `SELECT coalesce((SELECT value FROM system_state WHERE key=$1), '')`, keyWorker).Scan(&v); err != nil || v == "" {
		return nil, err
	}
	t, err := time.Parse(time.RFC3339, v)
	return &t, err
}

// Notice là lời nhắn của người vận hành trên trang trạng thái, ví dụ giờ bảo trì.
func Notice(ctx context.Context, db *pgxpool.Pool) (v string, err error) {
	err = db.QueryRow(ctx, `SELECT coalesce((SELECT value FROM system_state WHERE key=$1), '')`, keyNotice).Scan(&v)
	return v, err
}

func SetNotice(ctx context.Context, db *pgxpool.Pool, by audit.Actor, text string) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO system_state (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, keyNotice, text); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, 0, "status.notice", "", text)
	})
}
