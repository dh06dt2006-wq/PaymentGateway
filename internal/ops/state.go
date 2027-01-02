// Package ops lo việc vận hành bản cài: tự kiểm tra, mốc sao lưu và việc cần làm sau khi khôi phục.
package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

const (
	keyBackup   = "last_backup"
	keyVerified = "last_verified"
	keyRestored = "restored_from"
)

// State là các mốc thời gian của bản cài; nil là chưa từng.
type State struct {
	Backup, Verified *time.Time
	RestoredFrom     *time.Time // khác nil: vừa khôi phục, còn việc chưa ai xác nhận đã làm
}

// StaleBackup: đã từng sao lưu nhưng nay ngừng, thường do cron hỏng mà không ai biết.
func (s State) StaleBackup() bool { return s.Backup != nil && time.Since(*s.Backup) > 48*time.Hour }

func Load(ctx context.Context, db *pgxpool.Pool) (st State, err error) {
	for key, dst := range map[string]**time.Time{keyBackup: &st.Backup, keyVerified: &st.Verified, keyRestored: &st.RestoredFrom} {
		var v string
		err := db.QueryRow(ctx, `SELECT value FROM system_state WHERE key=$1`, key).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return st, err
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return st, err
		}
		*dst = &t
	}
	return st, nil
}

func mark(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO system_state (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, key, at.UTC().Format(time.RFC3339))
	return err
}

// MarkBackup ghi nhận vừa có bản sao lưu; verified là đã khôi phục thử thành công.
func MarkBackup(ctx context.Context, db *pgxpool.Pool, at time.Time, verified bool) error {
	key := keyBackup
	if verified {
		key = keyVerified
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return mark(ctx, tx, key, at) })
}

// AfterRestore đưa dữ liệu vừa khôi phục về trạng thái an toàn trước khi chạy lại. Database lúc này
// không biết gì về những việc xảy ra sau mốc sao lưu, nên:
//   - tạm dừng mọi lịch trừ thẻ: kỳ này có thể đã trừ rồi, chạy tiếp là trừ khách lần hai;
//   - lần hoàn tiền còn đang xếp hàng được coi như đã gửi: chỉ tra lại cổng, không gửi lần nữa;
//   - huỷ mọi phiên đăng nhập: người bị khoá sau mốc đó có thể vào lại được; link đặt mật khẩu và quyền hỗ trợ cũng vậy.
//
// API key đã thu hồi sau mốc đó cũng sống lại, nhưng không tự tắt được vì không biết key nào.
func AfterRestore(ctx context.Context, db *pgxpool.Pool, taken time.Time) (paused int64, err error) {
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE autopays SET status='paused', paused_reason='restored' WHERE status='active'`)
		if err != nil {
			return err
		}
		paused = tag.RowsAffected()
		for _, q := range []string{`UPDATE refunds SET sent_at=now() WHERE status='pending'`, `DELETE FROM admin_sessions`, `DELETE FROM password_links`, `DELETE FROM connect_codes`, `DELETE FROM system_state WHERE key='` + keyWorker + `'`, `UPDATE support_grants SET revoked_at=now() WHERE revoked_at IS NULL`} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		// Bản vừa dùng hiển nhiên là có và khôi phục được, nhưng chính nó thì chưa ghi điều đó.
		for key, at := range map[string]time.Time{keyRestored: taken, keyBackup: taken, keyVerified: time.Now()} {
			if err := mark(ctx, tx, key, at); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.CLI, 0, "system.restore", taken.UTC().Format(time.RFC3339), fmt.Sprintf("tạm dừng %d lịch trừ thẻ", paused))
	})
	return paused, err
}

// AckRestore xoá lời nhắc sau khôi phục.
func AckRestore(ctx context.Context, db *pgxpool.Pool, by audit.Actor) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM system_state WHERE key=$1`, keyRestored)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return audit.Write(ctx, tx, by, 0, "system.restore_ack", "", "")
	})
}

// Summary là những gì tìm thấy trong một database, để người khôi phục nhìn ra ngay nếu lấy nhầm bản.
type Summary struct {
	Merchants, Channels, Payments, Transactions int64
	Latest                                      *time.Time // lần có giao dịch gần nhất
}

// VerifyData kiểm tra dữ liệu đọc được trọn vẹn bằng khoá chính hiện có.
func VerifyData(ctx context.Context, db *pgxpool.Pool, svc *payment.Service, users *secret.Keyring) (s Summary, err error) {
	if _, err := svc.VerifySecrets(ctx, users); err != nil {
		return s, err
	}
	var off int64
	if err := db.QueryRow(ctx, `SELECT count(*) FROM (SELECT w.id FROM wallets w LEFT JOIN ledger_entries e ON e.wallet_id = w.id
		GROUP BY w.id HAVING w.balance <> coalesce(sum(e.amount),0)) x`).Scan(&off); err != nil {
		return s, err
	}
	if off > 0 {
		return s, fmt.Errorf("%d ví có số dư không khớp sổ cái", off)
	}
	err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM merchants), (SELECT count(*) FROM channels), (SELECT count(*) FROM payments),
		(SELECT count(*) FROM transactions), (SELECT max(created_at) FROM transactions)`).Scan(&s.Merchants, &s.Channels, &s.Payments, &s.Transactions, &s.Latest)
	return s, err
}
