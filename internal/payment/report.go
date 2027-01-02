package payment

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Báo cáo tính trên từng lần trả (transactions): khách đổi cổng giữa chừng thì mỗi cổng tính một lần.

// ReportLine là một dòng báo cáo. Tiền thu tính theo ngày tiền về, tiền hoàn theo ngày hoàn xong, nên một ngày có thể âm.
type ReportLine struct {
	Key      string // ngày, mã kênh hoặc website; rỗng: không qua website nào
	Currency string
	Tried    int64 // số lần trả đã có kết quả, theo ngày tạo
	Won      int64 // trong đó số lần thành công
	Paid     int64 // số lần tiền về
	Revenue  int64
	Refunds  int64 // số lần hoàn
	Refunded int64
	Lost     int64 // tiền mất vì thua khiếu nại
}

func (l ReportLine) Net() int64 { return l.Revenue - l.Refunded - l.Lost }

// SuccessRate là tỉ lệ thành công theo phần trăm; -1 khi chưa có lần trả nào.
func (l ReportLine) SuccessRate() int64 {
	if l.Tried == 0 {
		return -1
	}
	return (l.Won*100 + l.Tried/2) / l.Tried
}

const maxReportDays = 366

var reportKeys = map[string]string{
	"day":     `to_char(e.at AT TIME ZONE 'Asia/Ho_Chi_Minh', 'YYYY-MM-DD')`,
	"channel": `(SELECT code FROM channels WHERE id=e.channel_id)`,
	"site":    `coalesce((SELECT c.site FROM payments p JOIN connections c ON c.id=p.connection_id WHERE p.id=e.payment_id), '')`,
}

// Report gộp các khoản trong khoảng [from, to) theo by: day, channel hoặc site. Dòng cuối của mỗi tiền tệ không có ở đây,
// người gọi tự cộng bằng Totals.
func (s *Service) Report(ctx context.Context, merchantID int64, by string, from, to time.Time) ([]ReportLine, error) {
	key, ok := reportKeys[by]
	if !ok {
		return nil, errf(CodeInvalid, "không xem báo cáo theo %q được", by)
	}
	if !from.Before(to) || to.Sub(from) > maxReportDays*24*time.Hour {
		return nil, errf(CodeInvalid, "khoảng ngày phải từ 1 đến %d ngày", maxReportDays)
	}
	rows, err := s.db.Query(ctx, `SELECT `+key+` AS key, e.currency, sum(e.tried)::bigint, sum(e.won)::bigint, sum(e.paid)::bigint, sum(e.revenue)::bigint,
			sum(e.refunds)::bigint, sum(e.refunded)::bigint, sum(e.lost)::bigint FROM (
		SELECT t.created_at AS at, t.channel_id, t.payment_id, t.currency, 1 AS tried, (t.status='paid')::int AS won, 0 AS paid, 0 AS revenue, 0 AS refunds, 0 AS refunded, 0 AS lost
			FROM transactions t WHERE t.merchant_id=$1 AND t.created_at >= $2 AND t.created_at < $3 AND t.status IN ('paid','failed','expired')
		UNION ALL SELECT t.paid_at, t.channel_id, t.payment_id, t.paid_currency, 0, 0, 1, t.paid_amount, 0, 0, 0
			FROM transactions t WHERE t.merchant_id=$1 AND t.paid_at >= $2 AND t.paid_at < $3 AND t.status='paid'
		UNION ALL SELECT f.finished_at, t.channel_id, t.payment_id, f.currency, 0, 0, 0, 0, 1, f.amount, 0
			FROM refunds f JOIN transactions t ON t.id=f.transaction_id WHERE f.merchant_id=$1 AND f.finished_at >= $2 AND f.finished_at < $3 AND f.status='succeeded'
		UNION ALL SELECT d.updated_at, t.channel_id, t.payment_id, d.currency, 0, 0, 0, 0, 0, 0, d.amount
			FROM disputes d JOIN transactions t ON t.id=d.transaction_id WHERE d.merchant_id=$1 AND d.updated_at >= $2 AND d.updated_at < $3 AND d.status='lost'
		) e GROUP BY 1, 2 ORDER BY 1 DESC, 2`, merchantID, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ReportLine])
}

// Totals cộng các dòng theo từng tiền tệ, giữ thứ tự gặp.
func Totals(lines []ReportLine) (out []ReportLine) {
	at := map[string]int{}
	for _, l := range lines {
		i, ok := at[l.Currency]
		if !ok {
			i = len(out)
			at[l.Currency] = i
			out = append(out, ReportLine{Currency: l.Currency})
		}
		o := &out[i]
		o.Tried, o.Won, o.Paid, o.Revenue = o.Tried+l.Tried, o.Won+l.Won, o.Paid+l.Paid, o.Revenue+l.Revenue
		o.Refunds, o.Refunded, o.Lost = o.Refunds+l.Refunds, o.Refunded+l.Refunded, o.Lost+l.Lost
	}
	return out
}
