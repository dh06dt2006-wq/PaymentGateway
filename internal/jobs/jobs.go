// Package jobs chạy các tác vụ nền định kỳ.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
)

const pollEvery = 30 * time.Second

// Run chặn cho tới khi ctx bị huỷ.
func Run(ctx context.Context, svc *payment.Service, rec *recon.Service, reconAt time.Duration, log *slog.Logger) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		// Lấy hết việc tồn trước khi ngủ.
		for {
			n, err := svc.PollPending(ctx, payment.DefaultPollPolicy)
			if err != nil && ctx.Err() == nil {
				log.Error("bộ quét lỗi", "err", err)
			}
			if err != nil || n < payment.DefaultPollPolicy.Batch {
				break
			}
		}
		if err := rec.Tick(ctx, time.Now(), reconAt); err != nil && ctx.Err() == nil {
			log.Error("lịch đối soát lỗi", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
