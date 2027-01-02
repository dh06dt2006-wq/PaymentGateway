// Package recon đối soát giao dịch với cổng qua API hoặc file CSV.
// Đối soát chỉ báo chênh lệch, không bao giờ tự sửa số dư.
package recon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	maxPeriod      = 31 * 24 * time.Hour
	workers        = 5
	heartbeatEvery = 5 * time.Second
	staleAfter     = 5 * time.Minute
	dailyAttempts  = 3
)

var vnTime = time.FixedZone("ICT", 7*3600)

const (
	KindAmount          = "amount_mismatch"
	KindStatus          = "status_mismatch"
	KindMissingProvider = "missing_provider"
	KindMissingLocal    = "missing_local"
	KindDuplicate       = "duplicate"
	KindBadRow          = "bad_row"
	KindUnchecked       = "unchecked"
	KindReversed        = "reversed" // đã bị hoàn hoặc khiếu nại ở phía cổng
)

type Service struct {
	ctx context.Context // vòng đời máy chủ: huỷ thì các lượt đang chạy dừng
	db  *pgxpool.Pool
	pay *payment.Service
	log *slog.Logger
	wg  sync.WaitGroup
}

func New(ctx context.Context, db *pgxpool.Pool, pay *payment.Service, log *slog.Logger) *Service {
	return &Service{ctx: ctx, db: db, pay: pay, log: log}
}

// Wait chờ các lượt đang chạy ghi xong trạng thái.
func (s *Service) Wait() { s.wg.Wait() }

type Run struct {
	ID, MerchantID, ChannelID   int64
	ChannelCode, Currency       string
	Source, Trigger, Status     string
	From, To                    time.Time
	CreatedBy, Error, FileName  string
	Matched, Skipped            int64
	LocalAmount, ProviderAmount int64
	CreatedAt                   time.Time
	FinishedAt                  *time.Time
	Issues, Open                int64 // tổng chênh lệch, số chưa xử lý
}

// LastDay là ngày cuối cùng nằm trong kỳ.
func (r Run) LastDay() time.Time { return r.To.Add(-time.Second) }
func (r Run) Diff() int64        { return r.LocalAmount - r.ProviderAmount }

const runSelect = `SELECT r.id, r.merchant_id, r.channel_id, c.code, c.currency, r.source, r.trigger, r.status, r.period_from,
	r.period_to, r.created_by, r.error, r.file_name, r.matched, r.skipped, r.local_amount, r.provider_amount, r.created_at, r.finished_at,
	(SELECT count(*) FROM recon_items i WHERE i.run_id = r.id),
	(SELECT count(*) FROM recon_items i WHERE i.run_id = r.id AND i.resolved_at IS NULL)
	FROM recon_runs r JOIN channels c ON c.id = r.channel_id `

func (s *Service) Runs(ctx context.Context, merchantID, before int64, limit int) ([]Run, error) {
	rows, err := s.db.Query(ctx, runSelect+`WHERE r.merchant_id=$1 AND ($2::bigint = 0 OR r.id < $2) ORDER BY r.id DESC LIMIT $3`, merchantID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Run])
}

func (s *Service) Run(ctx context.Context, merchantID, id int64) (Run, error) {
	rows, err := s.db.Query(ctx, runSelect+`WHERE r.merchant_id=$1 AND r.id=$2`, merchantID, id)
	if err != nil {
		return Run{}, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return r, &payment.Error{Code: payment.CodeNotFound, Message: "không có lượt đối soát này"}
	}
	return r, err
}

type Item struct {
	ID                       int64
	Kind                     string
	Line                     int
	Ref, ProviderRef         string
	LocalStatus              string
	LocalAmount              *int64
	ProviderStatus           string
	ProviderAmount           *int64
	Note                     string
	ResolvedAt               *time.Time
	ResolvedBy, ResolvedNote string
	StatusNow                *string // trạng thái hiện tại của giao dịch; nil nếu hệ thống không có
}

func (s *Service) Items(ctx context.Context, merchantID, runID, after int64, limit int) ([]Item, error) {
	rows, err := s.db.Query(ctx, `SELECT i.id, i.kind, i.line, i.ref, i.provider_ref, i.local_status, i.local_amount, i.provider_status,
		i.provider_amount, i.note, i.resolved_at, i.resolved_by, i.resolved_note, t.status
		FROM recon_items i LEFT JOIN transactions t ON t.id = i.transaction_id
		WHERE i.merchant_id=$1 AND i.run_id=$2 AND i.id > $3 ORDER BY i.id LIMIT $4`, merchantID, runID, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
}

func (s *Service) Resolve(ctx context.Context, by audit.Actor, merchantID, runID, itemID int64, note string) error {
	if note = strings.TrimSpace(note); note == "" || len(note) > 1000 {
		return Error("Cần ghi chú cách xử lý (tối đa 1000 ký tự).")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var ref string
		err := tx.QueryRow(ctx, `UPDATE recon_items SET resolved_at=now(), resolved_by=$4, resolved_note=$5
			WHERE merchant_id=$1 AND run_id=$2 AND id=$3 AND resolved_at IS NULL RETURNING coalesce(nullif(ref,''), provider_ref)`,
			merchantID, runID, itemID, by.Name, note).Scan(&ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return Error("Dòng này không còn hoặc đã được xử lý.")
		}
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, by, merchantID, "recon.resolve", fmt.Sprintf("lượt %d, %s", runID, ref), note)
	})
}

func checkPeriod(from, to time.Time) error {
	if !to.After(from) {
		return Error("Ngày kết thúc phải từ ngày bắt đầu trở đi.")
	}
	if to.Sub(from) > maxPeriod {
		return Error("Mỗi lượt đối soát tối đa 31 ngày.")
	}
	return nil
}

var errBusy = Error("Kênh này đang có một lượt đối soát chạy dở. Hãy chờ xong rồi thử lại.")

func busy(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.ConstraintName == "recon_one_running" {
		return errBusy
	}
	return err
}

// StartAPI tạo lượt đối soát qua API và chạy ở nền.
func (s *Service) StartAPI(ctx context.Context, by audit.Actor, ch payment.Channel, from, to time.Time) (int64, error) {
	if err := checkPeriod(from, to); err != nil {
		return 0, err
	}
	var id int64
	status := "running"
	if !s.pay.CanCallProviders() { // worker sẽ nhận ở Tick
		status = "queued"
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by)
			VALUES ($1,$2,'api','manual',$6,$3,$4,$5) RETURNING id`, ch.MerchantID, ch.ID, from, to, by.Name, status).Scan(&id); err != nil {
			return busy(err)
		}
		return audit.Write(ctx, tx, by, ch.MerchantID, "recon.start", fmt.Sprintf("lượt %d", id), "API, kênh "+ch.Code)
	})
	if err != nil {
		return 0, err
	}
	if status == "running" {
		s.launch(ch.MerchantID, id, s.runAPI)
	}
	return id, nil
}

// Upload lưu file thành bản nháp để người dùng chọn cột.
func (s *Service) Upload(ctx context.Context, by audit.Actor, ch payment.Channel, from, to time.Time, name string, data []byte) (int64, error) {
	if err := checkPeriod(from, to); err != nil {
		return 0, err
	}
	if _, _, err := ParseCSV(data); err != nil {
		return 0, err
	}
	name = strings.ReplaceAll(strings.ToValidUTF8(name, "?"), "\x00", "?")
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by, file_name, file_data)
		VALUES ($1,$2,'file','manual','draft',$3,$4,$5,$6,$7) RETURNING id`, ch.MerchantID, ch.ID, from, to, by.Name, name, data).Scan(&id)
	return id, err
}

// Draft đọc lại file của một lượt, kèm cách chọn cột được đoán sẵn.
func (s *Service) Draft(ctx context.Context, merchantID, id int64) (Table, Mapping, error) {
	var data []byte
	err := s.db.QueryRow(ctx, `SELECT file_data FROM recon_runs WHERE merchant_id=$1 AND id=$2`, merchantID, id).Scan(&data)
	if err != nil {
		return Table{}, Mapping{}, err
	}
	return ParseCSV(data)
}

// StartFile chạy lượt nháp với cách chọn cột đã xác nhận.
func (s *Service) StartFile(ctx context.Context, by audit.Actor, merchantID, id int64, m Mapping) error {
	t, _, err := s.Draft(ctx, merchantID, id)
	if err != nil {
		return err
	}
	if err := m.check(len(t.Header)); err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE recon_runs SET status='running', heartbeat_at=now() WHERE merchant_id=$1 AND id=$2 AND status='draft'`, merchantID, id)
		if err != nil {
			return busy(err)
		}
		if tag.RowsAffected() == 0 {
			return Error("Lượt này đã được chạy.")
		}
		return audit.Write(ctx, tx, by, merchantID, "recon.start", fmt.Sprintf("lượt %d", id), "file CSV")
	})
	if err != nil {
		return err
	}
	s.launch(merchantID, id, func(ctx context.Context, r Run, c *collector) error { return s.runFile(ctx, r, c, t, m) })
	return nil
}

// launch chạy fn ở nền, giữ nhịp tim và ghi kết quả cuối.
func (s *Service) launch(merchantID, id int64, fn func(context.Context, Run, *collector) error) {
	s.wg.Go(func() {
		ctx, cancel := context.WithCancel(store.Merchant(s.ctx, merchantID))
		defer cancel()
		c := &collector{db: s.db, merchantID: merchantID, runID: id}
		s.wg.Go(func() {
			t := time.NewTicker(heartbeatEvery)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					// Lượt đã bị đánh dấu lỗi (tưởng là treo) thì dừng, không ghi đè.
					tag, err := s.db.Exec(ctx, `UPDATE recon_runs SET heartbeat_at=now(), matched=$2 WHERE id=$1 AND status='running'`, id, c.progress())
					if err == nil && tag.RowsAffected() == 0 {
						cancel()
					}
				}
			}
		})
		r, err := s.Run(ctx, merchantID, id)
		if err == nil {
			err = fn(ctx, r, c)
		}
		status, msg := "done", ""
		if err != nil {
			s.log.Error("đối soát lỗi", "run", id, "err", err)
			status, msg = "failed", "Lỗi hệ thống khi đối soát."
			if ctx.Err() != nil {
				msg = "Bị ngắt giữa chừng, hãy chạy lại."
			}
		}
		wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer wcancel()
		if _, err := s.db.Exec(wctx, `UPDATE recon_runs SET status=$2, error=$3, matched=$4, skipped=$5, local_amount=$6, provider_amount=$7,
			finished_at=now() WHERE id=$1 AND status='running'`, id, status, msg, c.matched, c.skipped, c.local, c.provider); err != nil {
			s.log.Error("không ghi được kết quả đối soát", "run", id, "err", err)
		}
	})
}

// collector gom kết quả so khớp từ nhiều luồng.
type collector struct {
	db                *pgxpool.Pool
	merchantID, runID int64
	mu                sync.Mutex
	matched, skipped  int64
	local, provider   int64
}

func (c *collector) progress() int64 { c.mu.Lock(); defer c.mu.Unlock(); return c.matched }

func (c *collector) total(local, provider int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.local, c.provider = c.local+local, c.provider+provider
}

func (c *collector) match() { c.mu.Lock(); defer c.mu.Unlock(); c.matched++ }

func (c *collector) issue(ctx context.Context, txID *int64, i Item) error {
	_, err := c.db.Exec(ctx, `INSERT INTO recon_items (merchant_id, run_id, transaction_id, kind, line, ref, provider_ref, local_status,
		local_amount, provider_status, provider_amount, note) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		c.merchantID, c.runID, txID, i.Kind, i.Line, i.Ref, i.ProviderRef, i.LocalStatus, i.LocalAmount, i.ProviderStatus, i.ProviderAmount, i.Note)
	return err
}

// remote là những gì cổng cho biết về một giao dịch, từ API hoặc file.
type remote struct {
	line          int
	paid, missing bool
	status        string
	amount        int64
	currency      string // rỗng: file không nói
	providerRef   string
}

// credited là số tiền hệ thống đã cộng; 0 nếu chưa cộng.
func credited(t payment.Transaction) int64 {
	if t.Status == "paid" && t.PaidAmount != nil {
		return *t.PaidAmount
	}
	return 0
}

// compare trả loại chênh lệch, rỗng nếu khớp.
func compare(t payment.Transaction, r remote) string {
	wrongCurrency := r.currency != "" && r.currency != t.Currency
	switch paid := t.Status == "paid"; {
	case r.paid && paid && (credited(t) != r.amount || wrongCurrency):
		return KindAmount
	case r.paid && !paid && (t.Amount != r.amount || wrongCurrency):
		return KindAmount
	case r.paid && !paid:
		return KindStatus
	case !r.paid && paid && r.missing:
		return KindMissingProvider
	case !r.paid && paid:
		return KindStatus
	}
	return ""
}

func (c *collector) check(ctx context.Context, t payment.Transaction, r remote) error {
	var pa int64
	if r.paid {
		pa = r.amount
	}
	c.total(credited(t), pa)
	kind := compare(t, r)
	if kind == "" {
		c.match()
		return nil
	}
	local := t.Amount
	if t.Status == "paid" {
		local = credited(t)
	}
	it := Item{Kind: kind, Line: r.line, Ref: t.Ref, ProviderRef: r.providerRef, LocalStatus: t.Status, LocalAmount: &local, ProviderStatus: r.status}
	if !r.missing {
		it.ProviderAmount = &r.amount
	}
	if r.currency != "" && r.currency != t.Currency && r.paid {
		it.Note = "cổng báo tiền tệ " + r.currency
	}
	return c.issue(ctx, &t.ID, it)
}

func (s *Service) runAPI(ctx context.Context, run Run, c *collector) error {
	rows, err := s.db.Query(ctx, `SELECT ref FROM transactions WHERE channel_id=$1 AND coalesce(paid_at, created_at) >= $2
		AND coalesce(paid_at, created_at) < $3 ORDER BY id`, run.ChannelID, run.From, run.To)
	if err != nil {
		return err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	work := make(chan string)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for ref := range work {
				if err := s.checkAPI(ctx, run, c, ref); err != nil {
					cancel(err)
				}
			}
		})
	}
feed:
	for _, ref := range refs {
		select {
		case work <- ref:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}

func (s *Service) checkAPI(ctx context.Context, run Run, c *collector, ref string) error {
	t, err := s.pay.GetTransaction(ctx, run.MerchantID, ref)
	if err != nil {
		return err
	}
	r, qerr := s.pay.QueryProvider(ctx, t)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Đọc lại sau khi hỏi: giao dịch có thể vừa được cộng trong lúc chờ cổng.
	if t, err = s.pay.GetTransaction(ctx, run.MerchantID, ref); err != nil {
		return err
	}
	if qerr != nil {
		s.log.Warn("đối soát: hỏi cổng lỗi", "ref", ref, "err", qerr)
		it := Item{Kind: KindUnchecked, Note: "không hỏi được cổng"}
		if errors.Is(qerr, gateway.ErrReversed) {
			it = Item{Kind: KindReversed, Note: "cổng báo đã hoàn tiền ở nơi khác; xem trên trang của cổng rồi ghi lại ở trang giao dịch"}
		}
		return c.odd(ctx, t, it, 0)
	}
	seen := remote{paid: r.Status == gateway.StatusPaid, missing: r.Status == gateway.StatusNotFound, status: string(r.Status),
		amount: r.Amount, currency: r.Currency, providerRef: r.ProviderTxnID}
	if t.Status == "paid" && compare(t, seen) == "" {
		n, _, err := s.pay.SyncReversals(ctx, t)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.log.Warn("đối soát: hỏi cổng về hoàn tiền và khiếu nại lỗi", "ref", ref, "err", err)
			return c.odd(ctx, t, Item{Kind: KindUnchecked, Note: "không hỏi được cổng về hoàn tiền và khiếu nại; khoá của kênh có thể thiếu quyền"}, r.Amount)
		}
		if n > 0 {
			return c.odd(ctx, t, Item{Kind: KindReversed, Note: "cổng có hoàn tiền hoặc khiếu nại mà hệ thống chưa biết; đã ghi vào thanh toán"}, r.Amount)
		}
	}
	return c.check(ctx, t, seen)
}

// odd ghi một dòng cần người xem mà không so được số tiền hai phía.
func (c *collector) odd(ctx context.Context, t payment.Transaction, it Item, provider int64) error {
	c.total(credited(t), provider)
	amount := t.Amount
	it.Ref, it.ProviderRef, it.LocalStatus, it.LocalAmount = t.Ref, t.ProviderTxnID, t.Status, &amount
	return c.issue(ctx, &t.ID, it)
}

func (s *Service) runFile(ctx context.Context, run Run, c *collector, table Table, m Mapping) error {
	rows := table.rows(m, run.Currency)
	var refs, pids []string
	for _, r := range rows {
		if r.ref != "" {
			refs = append(refs, r.ref)
		}
		if r.providerRef != "" {
			pids = append(pids, r.providerRef)
		}
	}
	found, err := s.pay.FindForRecon(ctx, run.ChannelID, refs, pids, run.From, run.To)
	if err != nil {
		return err
	}
	byRef, byPID := map[string]int{}, map[string]int{}
	for i, t := range found {
		byRef[t.Ref] = i
		if t.ProviderTxnID != "" {
			if _, dup := byPID[t.ProviderTxnID]; dup {
				byPID[t.ProviderTxnID] = -1 // không duy nhất: không dùng để khớp
			} else {
				byPID[t.ProviderTxnID] = i
			}
		}
	}

	groups := map[int][]row{} // vị trí trong found -> các dòng của giao dịch đó
	for _, r := range rows {
		i, ok := byRef[r.ref]
		if !ok {
			if i, ok = byPID[r.providerRef]; i < 0 {
				ok = false
			}
		}
		switch {
		case ok:
			groups[i] = append(groups[i], r)
		case r.bad != "":
			if err := c.issue(ctx, nil, Item{Kind: KindBadRow, Line: r.line, Ref: r.ref, ProviderRef: r.providerRef, ProviderStatus: r.status, Note: r.bad}); err != nil {
				return err
			}
		case !r.paid:
			c.skipped++
		default:
			c.total(0, r.amount)
			if err := c.issue(ctx, nil, Item{Kind: KindMissingLocal, Line: r.line, Ref: r.ref, ProviderRef: r.providerRef, ProviderStatus: r.status, ProviderAmount: &r.amount}); err != nil {
				return err
			}
		}
	}

	for i, t := range found {
		var main *row
		bad := false
		for _, r := range groups[i] {
			switch {
			case r.bad != "":
				bad = true
				if err := c.issue(ctx, &t.ID, Item{Kind: KindBadRow, Line: r.line, Ref: t.Ref, ProviderRef: r.providerRef, LocalStatus: t.Status, ProviderStatus: r.status, Note: r.bad}); err != nil {
					return err
				}
			case main == nil:
				main = &r
			case !r.paid: // lần thử không thành công của cùng đơn
				c.skipped++
			case !main.paid:
				c.skipped++
				main = &r
			default:
				c.total(0, r.amount)
				if err := c.issue(ctx, &t.ID, Item{Kind: KindDuplicate, Line: r.line, Ref: t.Ref, ProviderRef: r.providerRef, LocalStatus: t.Status,
					ProviderStatus: r.status, ProviderAmount: &r.amount, Note: fmt.Sprintf("trùng với dòng %d", main.line)}); err != nil {
					return err
				}
			}
		}
		switch {
		case main != nil:
			err = c.check(ctx, t, remote{line: main.line, paid: main.paid, status: main.status, amount: main.amount, providerRef: main.providerRef})
		case bad: // đã báo lỗi dòng, không báo thêm là thiếu
			c.total(credited(t), 0)
		case t.Status == "paid":
			err = c.check(ctx, t, remote{missing: true, providerRef: t.ProviderTxnID})
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Tick dọn lượt treo và khởi chạy đối soát hằng ngày khi tới giờ. An toàn khi nhiều bản cùng gọi.
func (s *Service) Tick(ctx context.Context, now time.Time, at time.Duration) error {
	ctx = store.System(ctx)
	if _, err := s.db.Exec(ctx, `UPDATE recon_runs SET status='failed', error='Bị ngắt giữa chừng, hãy chạy lại.', finished_at=now()
		WHERE status='running' AND heartbeat_at < now() - make_interval(secs => $1)`, staleAfter.Seconds()); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM recon_runs WHERE status='draft' AND created_at < now() - interval '1 day'`); err != nil {
		return err
	}
	if err := s.claim(ctx, `UPDATE recon_runs SET status='running', heartbeat_at=now() WHERE id IN (
		SELECT DISTINCT ON (r.channel_id) r.id FROM recon_runs r WHERE r.status='queued'
		AND NOT EXISTS (SELECT 1 FROM recon_runs x WHERE x.channel_id = r.channel_id AND x.status='running') ORDER BY r.channel_id, r.id)
		AND status='queued' RETURNING merchant_id, id`); err != nil {
		return err
	}
	y, m, d := now.In(vnTime).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, vnTime)
	if at < 0 || now.Before(today.Add(at)) {
		return nil
	}
	// Mọi kênh có giao dịch hôm qua, kể cả kênh đã tắt.
	return s.claim(ctx, `INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by)
		SELECT c.merchant_id, c.id, 'api', 'daily', 'running', $1, $2, 'lịch hằng ngày' FROM channels c
		WHERE EXISTS (SELECT 1 FROM transactions t WHERE t.channel_id = c.id AND coalesce(t.paid_at, t.created_at) >= $1 AND coalesce(t.paid_at, t.created_at) < $2)
		AND (SELECT count(*) FROM recon_runs r WHERE r.channel_id = c.id AND r.trigger = 'daily' AND r.period_from = $1 AND r.period_to = $2) < $3
		ON CONFLICT DO NOTHING RETURNING merchant_id, id`, today.AddDate(0, 0, -1), today, dailyAttempts)
}

// claim chạy câu lệnh nhận việc rồi khởi chạy các lượt vừa nhận được.
func (s *Service) claim(ctx context.Context, sql string, args ...any) error {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	type key struct{ Merchant, ID int64 }
	started, err := pgx.CollectRows(rows, pgx.RowToStructByPos[key])
	if err != nil {
		if busy(err) == errBusy { // bản khác vừa nhận trước
			return nil
		}
		return err
	}
	for _, k := range started {
		s.launch(k.Merchant, k.ID, s.runAPI)
	}
	return nil
}
