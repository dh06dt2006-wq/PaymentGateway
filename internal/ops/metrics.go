package ops

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

var labelText = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// Metrics ghi các con số theo định dạng văn bản của Prometheus. Chỉ có tổng của cả hệ thống, không có tên merchant.
func Metrics(ctx context.Context, db *pgxpool.Pool, w io.Writer) error {
	ctx, cancel := context.WithTimeout(store.System(ctx), 10*time.Second)
	defer cancel()
	type sample struct {
		Label string
		Value float64
	}
	for _, m := range []struct {
		name, help, label, sql string
		args                   []any
	}{
		{"pgw_worker_seen_seconds", "Số giây từ lần cuối tiến trình nền còn chạy; -1 là chưa từng.", "", `SELECT '', coalesce((SELECT extract(epoch FROM now()-value::timestamptz) FROM system_state WHERE key='` + keyWorker + `'), -1)::float8`, nil},
		{"pgw_backup_age_seconds", "Tuổi của bản sao lưu gần nhất; -1 là chưa có.", "", `SELECT '', coalesce((SELECT extract(epoch FROM now()-value::timestamptz) FROM system_state WHERE key='` + keyBackup + `'), -1)::float8`, nil},
		{"pgw_incidents_open", "Sự cố đang mở.", "kind", `SELECT k, (SELECT count(*) FROM incidents WHERE kind=k AND ended_at IS NULL)::float8 FROM unnest($1::text[]) k ORDER BY 1`, []any{[]string{KindBackup, KindChannel, KindHooks, KindMail, KindProvider, KindSite}}},
		{"pgw_webhooks_waiting", "Webhook chờ gửi về website: late là quá hạn 10 phút, dead là đã hết lượt thử.", "state", `SELECT s, count(o.id)::float8 FROM unnest(array['dead','late','waiting']) s LEFT JOIN outbox o ON o.delivered_at IS NULL
			AND s = CASE WHEN o.attempts >= $1 THEN 'dead' WHEN o.next_attempt_at < now()-interval '10 minutes' THEN 'late' ELSE 'waiting' END GROUP BY s ORDER BY 1`, []any{notify.MaxAttempts}},
		{"pgw_transactions_open", "Giao dịch chưa có kết quả.", "status", `SELECT s, (CASE s WHEN 'pending' THEN (SELECT count(*) FROM transactions WHERE status='pending') ELSE (SELECT count(*) FROM transactions WHERE status='review') END)::float8 FROM unnest(array['pending','review']) s`, nil},
		{"pgw_refunds_pending", "Lần hoàn tiền chưa có kết quả.", "", `SELECT '', count(*)::float8 FROM refunds WHERE status='pending'`, nil},
		{"pgw_mails_waiting", "Email chờ gửi.", "", `SELECT '', count(*)::float8 FROM mails`, nil},
		{"pgw_attempts_15m", "Lần thử thanh toán tạo trong 15 phút qua, theo cổng.", "provider", `SELECT c.provider, count(*)::float8 FROM transactions t JOIN channels c ON c.id=t.channel_id WHERE t.created_at > now()-interval '15 minutes' GROUP BY 1 ORDER BY 1`, nil},
		{"pgw_attempts_unreachable_15m", "Trong đó, số lần không tới được cổng.", "provider", `SELECT c.provider, count(*)::float8 FROM transactions t JOIN channels c ON c.id=t.channel_id JOIN transaction_events e ON e.transaction_id=t.id AND e.source='create' AND e.note=$1
			WHERE t.created_at > now()-interval '15 minutes' AND t.failure_reason='create_failed' GROUP BY 1 ORDER BY 1`, []any{payment.Unreachable}},
	} {
		rows, _ := db.Query(ctx, m.sql, m.args...)
		ss, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sample])
		if err != nil {
			return fmt.Errorf("%s: %w", m.name, err)
		}
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %[1]s gauge\n", m.name, m.help)
		for _, s := range ss {
			if m.label == "" {
				fmt.Fprintf(w, "%s %g\n", m.name, s.Value)
				continue
			}
			fmt.Fprintf(w, "%s{%s=\"%s\"} %g\n", m.name, m.label, labelText.Replace(s.Label), s.Value)
		}
	}
	p := db.Stat()
	fmt.Fprintf(w, "# TYPE pgw_db_connections gauge\npgw_db_connections{state=\"used\"} %d\npgw_db_connections{state=\"max\"} %d\n# TYPE pgw_goroutines gauge\npgw_goroutines %d\n",
		p.AcquiredConns(), p.MaxConns(), runtime.NumGoroutine())
	return nil
}
