package ops

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func TestMonitor(t *testing.T) {
	t.Parallel()
	db := testdb.New(t)
	ctx := store.System(context.Background())
	log := slog.New(slog.DiscardHandler)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	tick := func() {
		t.Helper()
		if err := Tick(ctx, db, log); err != nil {
			t.Fatal(err)
		}
	}
	// mails trả "người nhận: tiêu đề" của các thư mới rồi xoá đi.
	mails := func() string {
		t.Helper()
		rows, _ := db.Query(ctx, `WITH d AS (DELETE FROM mails RETURNING id, recipient, subject) SELECT recipient || ': ' || subject FROM d ORDER BY recipient, id`)
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, "\n")
	}
	open := func(merchant int64) (out string) {
		t.Helper()
		is, err := Incidents(store.Merchant(ctx, merchant), db, merchant, 0)
		if merchant == 0 {
			is, err = Incidents(ctx, db, 0, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range is {
			out += i.Title() + ";"
		}
		return out
	}
	status := func() (out string) {
		t.Helper()
		s, err := PublicStatus(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range s.Parts {
			if !p.OK {
				out += p.Name + ";"
			}
		}
		if s.OK != (out == "") {
			t.Error("trạng thái chung không khớp từng phần", s)
		}
		return out
	}
	exec(`INSERT INTO merchants (code, name, webhook_url) VALUES ('a','Shop A','https://a.example/hook?token=bi-mat'), ('b','Shop B','')`)
	exec(`INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ('van-hanh@x','x',true), ('chu-a@x','x',false), ('xem-a@x','x',false)`)
	exec(`INSERT INTO merchant_users (merchant_id, user_id, role) VALUES (1,2,'admin'), (1,3,'viewer')`)
	exec(`INSERT INTO channels (merchant_id, uid, code, provider, name, currency, min_amount, max_amount) SELECT m, 'c'||m, 'main', 'vnpay', 'Kênh '||m, 'VND', 1, 10 FROM generate_series(1,2) m`)
	n := 0
	// attempts thêm các lần thử của một merchant; note rỗng là tạo được.
	attempts := func(merchant, count int, note string) {
		t.Helper()
		for range count {
			n++
			exec(`WITH t AS (INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, failure_reason, expires_at)
				VALUES ($1,$1,'r'||$2::int,'q'||$2::int,'u',5,'VND',CASE WHEN $3='' THEN 'pending' ELSE 'failed' END,CASE WHEN $3='' THEN '' ELSE 'create_failed' END,now()) RETURNING id)
				INSERT INTO transaction_events (transaction_id, from_status, to_status, source, note) SELECT id,'pending','failed','create',$3 FROM t`, merchant, n, note)
		}
	}
	age := func(by string) { exec(`UPDATE transactions SET created_at=created_at-$1::interval`, by) }
	// calm làm như đã qua đủ lâu kể từ lần cuối thấy sự cố.
	calm := func() {
		t.Helper()
		exec(`UPDATE incidents SET started_at=started_at-interval '20 minutes', seen_at=seen_at-interval '20 minutes' WHERE ended_at IS NULL`)
		tick()
	}

	if s := status(); s != "Báo kết quả về website;" {
		t.Error("tiến trình nền chưa chạy lần nào", s)
	}
	attempts(1, 5, "")
	tick()
	if s := status() + open(0) + open(1) + mails(); s != "" {
		t.Error("đang bình thường mà báo sự cố", s)
	}

	// Chỉ một merchant lỗi trong khi merchant khác vẫn chạy: chưa phải lỗi của cổng.
	attempts(2, 5, "")
	attempts(1, 6, payment.Unreachable)
	tick()
	if s := status() + open(0) + open(1); s != "" {
		t.Error("lỗi của riêng một merchant không phải sự cố của cổng", s)
	}
	attempts(2, 6, payment.Unreachable)
	tick()
	tick()
	if s := status() + open(0); s != "VNPAY;Không gọi được cổng VNPAY;" {
		t.Error(s)
	}
	if s := mails(); s != "van-hanh@x: Không gọi được cổng VNPAY" {
		t.Error("báo đúng một lần, đúng người", s)
	}
	age("16 minutes")
	tick()
	if s := status(); s != "VNPAY;" {
		t.Error("vừa hết đã đóng thì lỗi chập chờn thành nhiều sự cố", s)
	}
	calm()
	if s := status() + open(0); s != "" {
		t.Error(s)
	}
	if s := mails(); s != "van-hanh@x: Đã hết: Không gọi được cổng VNPAY" {
		t.Error(s)
	}
	if s, _ := PublicStatus(ctx, db); len(s.History) != 1 || s.History[0].EndedAt == nil {
		t.Error("trang trạng thái phải có lịch sử", s.History)
	}
	attempts(1, 3, payment.Unreachable)
	attempts(2, 3, payment.Unreachable)
	tick()
	if s := open(0) + mails(); s != "Không gọi được cổng VNPAY;" {
		t.Error("lỗi lại trong vài giờ thì ghi nhận nhưng không gửi thêm email", s)
	}
	age("2 hours")
	calm()
	mails()

	// Key sai: việc của riêng merchant đó, không lên trang trạng thái và không tới người vận hành.
	attempts(1, 1, "")
	attempts(1, 3, "Invalid signature")
	exec(`INSERT INTO outbox (merchant_id, event_id, type, payload, attempts, last_error, next_attempt_at) VALUES (1,'e1','payment.paid','{}',5,'mã 500',now()+interval '1 hour')`)
	tick()
	if s := open(1); s != "Website không nhận được tin: https://a.example;Kênh thanh toán đang lỗi: Kênh 1;" && s != "Kênh thanh toán đang lỗi: Kênh 1;Website không nhận được tin: https://a.example;" {
		t.Error(s)
	}
	if s := status() + open(0) + open(2); s != "" {
		t.Error("lộ chuyện của merchant", s)
	}
	if s := mails(); !strings.Contains(s, "chu-a@x: Kênh thanh toán đang lỗi: Kênh 1 (Shop A)") || strings.Contains(s, "van-hanh@x") || strings.Contains(s, "xem-a@x") {
		t.Error(s)
	}
	if is, err := Incidents(store.Merchant(context.Background(), 2), db, 1, time.Hour); err != nil || len(is) != 0 {
		t.Error("merchant b đọc được sự cố của a", is, err)
	}
	attempts(1, 1, "") // sửa key xong
	exec(`UPDATE outbox SET delivered_at=now()`)
	calm()
	if s := open(1); s != "" {
		t.Error(s)
	}
	mails()

	// Tiến trình nền dừng: trang trạng thái thấy ngay, lúc chạy lại thì ghi bù quãng đã mất.
	exec(`UPDATE system_state SET value=to_char((now()-interval '2 hours') AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"') WHERE key='worker_seen'`)
	if s := status(); s != "Báo kết quả về website;" {
		t.Error(s)
	}
	exec(`INSERT INTO outbox (merchant_id, event_id, type, payload, next_attempt_at) VALUES (1,'e2','payment.paid','{}',now()-interval '1 hour')`)
	tick()
	if s := open(0); s != "Gửi webhook bị chậm;" {
		t.Error(s)
	}
	if s := mails(); s != "van-hanh@x: Tác vụ nền bị dừng\nvan-hanh@x: Gửi webhook bị chậm" {
		t.Error(s)
	}
	tick()
	if s := mails(); s != "" {
		t.Error("báo lặp", s)
	}

	// Sao lưu hỏng là chuyện nội bộ, không lên trang công khai.
	exec(`UPDATE outbox SET delivered_at=now()`)
	calm()
	if err := MarkBackup(ctx, db, time.Now().Add(-72*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	tick()
	if s := open(0) + status(); s != "Sao lưu đã ngừng;" {
		t.Error(s)
	}
	if err := SetNotice(ctx, db, audit.CLI, "Bảo trì lúc 2 giờ"); err != nil {
		t.Fatal(err)
	}
	if s, err := PublicStatus(ctx, db); err != nil || s.Notice != "Bảo trì lúc 2 giờ" || len(s.History) != 4 {
		t.Error(s, err)
	}

	var b bytes.Buffer
	if err := Metrics(context.Background(), db, &b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`pgw_incidents_open{kind="backup"} 1`, `pgw_attempts_15m{provider="vnpay"} 5`, "pgw_refunds_pending 0", `pgw_webhooks_waiting{state="late"} 0`, `pgw_db_connections{state="max"}`} {
		if !strings.Contains(b.String(), want) {
			t.Error("thiếu", want)
		}
	}
	if s := regexp.MustCompile(`pgw_backup_age_seconds (\d+)`).FindString(b.String()); !strings.HasPrefix(s, "pgw_backup_age_seconds 2592") {
		t.Error(s)
	}
	for line := range strings.Lines(b.String()) {
		if !regexp.MustCompile(`^(# (HELP|TYPE) .+|[a-z_0-9]+(\{[a-z]+="[^"]*"\})? -?[0-9.e+]+)\n$`).MatchString(line) {
			t.Error("sai định dạng", line)
		}
		if strings.Contains(line, "Shop") || strings.Contains(line, "a.example") {
			t.Error("số liệu lộ tên merchant", line)
		}
	}
}

func TestTickAlone(t *testing.T) { // hai bản worker cùng chạy: một bản làm, bản kia bỏ qua chứ không chờ
	t.Parallel()
	db := testdb.New(t)
	ctx := store.System(context.Background())
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('pgw.watch'))`); err != nil {
		t.Fatal(err)
	}
	if err := Tick(ctx, db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if seen, err := workerSeen(ctx, db); err != nil || seen != nil {
		t.Error(seen, err)
	}
}
