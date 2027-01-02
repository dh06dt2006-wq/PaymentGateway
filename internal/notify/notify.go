// Package notify gửi webhook có chữ ký về hệ thống của merchant.
//
// Sự kiện được ghi vào bảng outbox trong cùng transaction với thay đổi trạng
// thái, nên không mất và không gửi khống. Mỗi sự kiện có thể tới nhiều lần.
package notify

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/safehttp"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	timeout     = 10 * time.Second
	batch       = 50
	perMerchant = 10 // một merchant chậm không chiếm hết lượt gửi
	concurrency = 10
	MaxAttempts = 10
	overlap     = 48 * time.Hour // thời gian ký bằng cả khoá cũ sau khi đổi
)

// Khoảng chờ sau lần gửi thứ 1, 2, … tổng cộng khoảng 11 giờ. Mỗi khoảng phải
// dài hơn timeout vì nó cũng là thời gian giữ chỗ khi đang gửi.
var backoff = []float64{30, 60, 120, 300, 900, 1800, 3600, 3 * 3600, 6 * 3600, 6 * 3600}

type Error string

func (e Error) Error() string { return string(e) }

// ConnectionAAD gắn khoá ký với đúng một website đã kết nối.
func ConnectionAAD(id int64) string { return fmt.Sprintf("connection:%d:webhook_secret", id) }

func aad(merchantID int64) string { return fmt.Sprintf("merchant:%d:webhook_secret", merchantID) }

type Service struct {
	db           *pgxpool.Pool
	box          *secret.Box
	client       *http.Client
	allowPrivate bool
	log          *slog.Logger
}

// New: allowPrivate cho phép http và địa chỉ nội bộ, chỉ dùng khi mọi merchant đều tin cậy.
func New(db *pgxpool.Pool, box *secret.Box, allowPrivate bool, log *slog.Logger) *Service {
	return &Service{db: db, box: box, client: safehttp.Client(timeout, allowPrivate), allowPrivate: allowPrivate, log: log}
}

type envelope struct {
	EventID   string    `json:"event_id"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Data      any       `json:"data"`
}

// Enqueue ghi một sự kiện cho URL chung của merchant nếu có, và cho website đã tạo ra khoản này nếu nó còn kết nối
// (connectionID khác 0). Phải gọi trong transaction của thay đổi.
func Enqueue(ctx context.Context, tx pgx.Tx, merchantID, connectionID, transactionID int64, typ string, data any) error {
	for _, target := range []string{
		`SELECT id, nullif($2::bigint,0), $3, $4, $5, NULL::bigint FROM merchants WHERE id=$1 AND webhook_url <> '' AND $6::bigint IS NOT NULL`,
		`SELECT merchant_id, nullif($2::bigint,0), $3, $4, $5, id FROM connections WHERE merchant_id=$1 AND id=$6 AND disconnected_at IS NULL`,
	} {
		id := "evt_" + rand.Text()
		body, err := json.Marshal(envelope{id, typ, time.Now().UTC(), data})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO outbox (merchant_id, transaction_id, event_id, type, payload, connection_id) `+target, merchantID, transactionID, id, typ, string(body), connectionID); err != nil {
			return err
		}
		if connectionID == 0 {
			break
		}
	}
	return nil
}

type Endpoint struct {
	URL       string
	HasSecret bool
	OldUntil  *time.Time // khoá cũ còn được dùng tới lúc này
}

func (s *Service) Endpoint(ctx context.Context, merchantID int64) (e Endpoint, err error) {
	err = s.db.QueryRow(ctx, `SELECT webhook_url, webhook_secret <> '', CASE WHEN webhook_secret_old_until > now() THEN webhook_secret_old_until END
		FROM merchants WHERE id=$1`, merchantID).Scan(&e.URL, &e.HasSecret, &e.OldUntil)
	return e, err
}

func (s *Service) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || len(raw) > 1000 || (u.Scheme != "https" && !(s.allowPrivate && u.Scheme == "http")) {
		if s.allowPrivate {
			return Error("URL phải là http(s) đầy đủ, không kèm tài khoản.")
		}
		return Error("URL phải là https đầy đủ, không kèm tài khoản.")
	}
	return nil
}

// SetURL đặt URL nhận webhook; rỗng là ngừng tạo sự kiện mới. Lần đầu sẽ sinh
// khoá ký và trả về đúng một lần.
func (s *Service) SetURL(ctx context.Context, by audit.Actor, merchantID int64, raw string) (newSecret string, err error) {
	if raw = strings.TrimSpace(raw); raw != "" {
		if err := s.checkURL(raw); err != nil {
			return "", err
		}
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var old, sec string
		if err := tx.QueryRow(ctx, `SELECT webhook_url, webhook_secret FROM merchants WHERE id=$1 FOR UPDATE`, merchantID).Scan(&old, &sec); err != nil {
			return err
		}
		if raw != "" && sec == "" {
			newSecret = "whsec_" + rand.Text() + rand.Text()
			var err error
			if sec, err = s.box.Seal(ctx, tx, merchantID, newSecret, aad(merchantID)); err != nil {
				return err
			}
		}
		if old == raw && newSecret == "" {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE merchants SET webhook_url=$2, webhook_secret=$3 WHERE id=$1`, merchantID, raw, sec); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "webhook.update", "webhook", old+" → "+raw)
	})
	if err != nil {
		return "", err
	}
	return newSecret, nil
}

// ReplaceSecret sinh khoá ký mới, có hiệu lực ngay cho cả tin đang chờ gửi lại. Trong 48 giờ
// tiếp theo mỗi tin mang cả chữ ký bằng khoá cũ, để merchant đổi khoá mà không mất tin nào.
func (s *Service) ReplaceSecret(ctx context.Context, by audit.Actor, merchantID int64) (string, error) {
	sec := "whsec_" + rand.Text() + rand.Text()
	return sec, pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		enc, err := s.box.Seal(ctx, tx, merchantID, sec, aad(merchantID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE merchants SET webhook_secret_old=webhook_secret, webhook_secret_old_until=now() + make_interval(secs => $3),
			webhook_secret=$2 WHERE id=$1`, merchantID, enc, overlap.Seconds()); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "webhook.replace_secret", "webhook", "")
	})
}

// DropOldSecret ngừng dùng khoá cũ ngay, khi khoá cũ bị lộ hoặc merchant đã đổi xong.
func (s *Service) DropOldSecret(ctx context.Context, by audit.Actor, merchantID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE merchants SET webhook_secret_old='', webhook_secret_old_until=NULL WHERE id=$1`, merchantID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "webhook.drop_old_secret", "webhook", "")
	})
}

// Reseal niêm phong lại khoá ký chưa dùng khoá hiện tại của merchant. merchantID 0 là mọi merchant.
func Reseal(ctx context.Context, tx pgx.Tx, box *secret.Box, merchantID int64, dryRun bool) (int, error) {
	type row struct {
		ID          int64
		Secret, Old string
	}
	rows, _ := tx.Query(ctx, `SELECT id, webhook_secret, webhook_secret_old FROM merchants WHERE webhook_secret <> '' AND ($1::bigint = 0 OR id=$1) ORDER BY id FOR UPDATE`, merchantID)
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range all {
		dirty := false
		for _, v := range []*string{&r.Secret, &r.Old} {
			if *v == "" {
				continue
			}
			enc, changed, err := box.Reseal(ctx, tx, r.ID, *v, aad(r.ID), dryRun)
			if err != nil {
				return 0, fmt.Errorf("khoá webhook của merchant %d: %w", r.ID, err)
			}
			*v, dirty = enc, dirty || changed
		}
		if !dirty {
			continue
		}
		if n++; dryRun {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE merchants SET webhook_secret=$2, webhook_secret_old=$3 WHERE id=$1`, r.ID, r.Secret, r.Old); err != nil {
			return 0, err
		}
	}
	type site struct {
		ID, MerchantID int64
		Secret         string
	}
	rows, _ = tx.Query(ctx, `SELECT id, merchant_id, webhook_secret FROM connections WHERE webhook_secret <> '' AND ($1::bigint = 0 OR merchant_id=$1) ORDER BY id FOR UPDATE`, merchantID)
	sites, err := pgx.CollectRows(rows, pgx.RowToStructByPos[site])
	if err != nil {
		return 0, err
	}
	for _, c := range sites {
		enc, changed, err := box.Reseal(ctx, tx, c.MerchantID, c.Secret, ConnectionAAD(c.ID), dryRun)
		if err != nil {
			return 0, fmt.Errorf("khoá webhook của kết nối %d: %w", c.ID, err)
		}
		if !changed {
			continue
		}
		if n++; dryRun {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE connections SET webhook_secret=$2 WHERE id=$1`, c.ID, enc); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// Ping xếp một tin gửi thử.
func (s *Service) Ping(ctx context.Context, by audit.Actor, merchantID int64) error {
	e, err := s.Endpoint(ctx, merchantID)
	if err != nil {
		return err
	}
	if e.URL == "" {
		return Error("Cần đặt URL trước khi gửi thử.")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := Enqueue(ctx, tx, merchantID, 0, 0, "ping", map[string]string{"message": "Tin gửi thử từ PaymentGateway"}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "webhook.ping", "webhook", "")
	})
}

// Retry đưa một tin chưa gửi được về đầu hàng đợi với đủ số lần thử.
func (s *Service) Retry(ctx context.Context, by audit.Actor, merchantID, id int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var event string
		err := tx.QueryRow(ctx, `UPDATE outbox SET attempts=0, next_attempt_at=now() WHERE merchant_id=$1 AND id=$2 AND delivered_at IS NULL
			RETURNING event_id`, merchantID, id).Scan(&event)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Tin này không còn hoặc đã gửi thành công.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "webhook.retry", event, "")
	})
}

type Delivery struct {
	ID            int64
	EventID, Type string
	Ref, Site     *string // Site: gửi cho website đã kết nối, nil là URL chung
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	DeliveredAt   *time.Time
	CreatedAt     time.Time
}

// State: delivered, dead (hết lượt thử) hoặc waiting.
func (d Delivery) State() string {
	switch {
	case d.DeliveredAt != nil:
		return "delivered"
	case d.Attempts >= MaxAttempts:
		return "dead"
	}
	return "waiting"
}

// List trả tin mới nhất trước; transactionID khác 0 thì chỉ của giao dịch đó.
func (s *Service) List(ctx context.Context, merchantID, transactionID int64, onlyDead bool, before int64, limit int) ([]Delivery, error) {
	rows, err := s.db.Query(ctx, `SELECT o.id, o.event_id, o.type, t.ref, c.site, o.attempts, o.next_attempt_at, o.last_error, o.delivered_at, o.created_at
		FROM outbox o LEFT JOIN transactions t ON t.id = o.transaction_id LEFT JOIN connections c ON c.id = o.connection_id
		WHERE o.merchant_id=$1 AND ($2::bigint = 0 OR o.transaction_id = $2) AND (NOT $3 OR (o.delivered_at IS NULL AND o.attempts >= $4))
		AND ($5::bigint = 0 OR o.id < $5) ORDER BY o.id DESC LIMIT $6`, merchantID, transactionID, onlyDead, MaxAttempts, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Delivery])
}

// DeadCount đếm tin đã hết lượt thử mà chưa gửi được.
func (s *Service) DeadCount(ctx context.Context, merchantID int64) (n int, err error) {
	err = s.db.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE merchant_id=$1 AND delivered_at IS NULL AND attempts >= $2`, merchantID, MaxAttempts).Scan(&n)
	return n, err
}

type job struct {
	ID, MerchantID  int64
	EventID, Body   string
	URL, SecretText string
	ConnectionID    int64  // khác 0: gửi cho một website đã kết nối
	OldSecret       string // rỗng nếu không trong thời gian chuyển khoá
}

// Deliver gửi một lô tin tới hạn, trả số tin đã nhận xử lý. Nhiều bản gọi song song được.
func (s *Service) Deliver(ctx context.Context) (int, error) {
	// Tăng attempts và dời next_attempt_at ngay lúc nhận: tiến trình chết giữa chừng thì tin tự quay lại.
	rows, err := s.db.Query(store.System(ctx), `WITH ranked AS (
			SELECT o.id, o.next_attempt_at, row_number() OVER (PARTITION BY o.merchant_id, o.connection_id ORDER BY o.next_attempt_at, o.id) AS rn
			FROM outbox o JOIN merchants m ON m.id = o.merchant_id AND (o.connection_id IS NOT NULL OR m.webhook_url <> '')
			WHERE o.delivered_at IS NULL AND o.attempts < $1 AND o.next_attempt_at <= now()
		), picked AS (
			SELECT o.id FROM outbox o WHERE o.id IN (SELECT id FROM ranked WHERE rn <= $2 ORDER BY next_attempt_at, id LIMIT $3)
			AND o.delivered_at IS NULL AND o.attempts < $1 AND o.next_attempt_at <= now() FOR UPDATE SKIP LOCKED
		)
		UPDATE outbox o SET attempts = o.attempts + 1, next_attempt_at = now() + make_interval(secs => ($4::float8[])[o.attempts + 1])
		FROM picked p, merchants m, (SELECT id, webhook_url, webhook_secret FROM connections UNION ALL SELECT 0, '', '') c
		WHERE o.id = p.id AND m.id = o.merchant_id AND c.id = coalesce(o.connection_id, 0)
		RETURNING o.id, o.merchant_id, o.event_id, o.payload, CASE WHEN c.id > 0 THEN c.webhook_url ELSE m.webhook_url END, CASE WHEN c.id > 0 THEN c.webhook_secret ELSE m.webhook_secret END,
			c.id, CASE WHEN c.id = 0 AND m.webhook_secret_old_until > now() THEN m.webhook_secret_old ELSE '' END`, MaxAttempts, perMerchant, batch, backoff)
	if err != nil {
		return 0, err
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if err != nil {
		return 0, err
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for _, j := range jobs {
		ctx := store.Merchant(ctx, j.MerchantID)
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			msg := s.send(ctx, j)
			// Ghi kết quả kể cả khi máy chủ đang dừng, để không gửi lặp thừa.
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := s.db.Exec(wctx, `UPDATE outbox SET last_error=$2, delivered_at = CASE WHEN $2 = '' THEN now() ELSE delivered_at END WHERE id=$1`, j.ID, msg); err != nil {
				s.log.Error("không ghi được kết quả gửi webhook", "event", j.EventID, "err", err)
			}
		})
	}
	wg.Wait()
	return len(jobs), nil
}

// Sign trả giá trị header X-Signature; nhiều khoá thì mỗi khoá một phần v1.
func Sign(t time.Time, body string, keys ...string) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	out := "t=" + ts
	for _, key := range keys {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(ts + "." + body))
		out += ",v1=" + hex.EncodeToString(m.Sum(nil))
	}
	return out
}

// send trả chuỗi rỗng khi thành công, ngược lại là lý do hiện cho merchant.
func (s *Service) send(ctx context.Context, j job) string {
	var keys []string
	bound := aad(j.MerchantID)
	if j.ConnectionID != 0 {
		bound = ConnectionAAD(j.ConnectionID)
	}
	for _, enc := range []string{j.SecretText, j.OldSecret} {
		if enc == "" {
			continue
		}
		key, err := s.box.Open(ctx, s.db, j.MerchantID, enc, bound)
		if err != nil {
			s.log.Error("không giải mã được khoá webhook", "merchant", j.MerchantID, "err", err)
			return "lỗi cấu hình khoá ký"
		}
		keys = append(keys, key)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.URL, strings.NewReader(j.Body))
	if err != nil {
		return "URL không hợp lệ"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "PaymentGateway-Webhook/1")
	req.Header.Set("X-Event-Id", j.EventID)
	req.Header.Set("X-Signature", Sign(time.Now(), j.Body, keys...))
	res, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		switch {
		case errors.Is(err, safehttp.ErrBlocked):
			return "URL trỏ tới địa chỉ nội bộ nên bị chặn"
		case errors.As(err, &ue) && ue.Timeout():
			return "quá thời gian chờ"
		}
		s.log.Warn("gửi webhook lỗi", "event", j.EventID, "err", err)
		return "không kết nối được"
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10)) // đọc hết để dùng lại kết nối; không lưu nội dung
	if res.StatusCode/100 != 2 {
		return "máy chủ trả HTTP " + strconv.Itoa(res.StatusCode)
	}
	return ""
}
