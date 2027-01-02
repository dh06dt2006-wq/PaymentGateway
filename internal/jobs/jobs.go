// Package jobs chạy các tác vụ nền định kỳ.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/loop"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
)

const (
	pollEvery    = 30 * time.Second
	deliverEvery = 5 * time.Second
	autopayEvery = 5 * time.Second
	refundEvery  = 5 * time.Second
)

// Deliver gửi webhook về merchant cho tới khi ctx bị huỷ.
func Deliver(ctx context.Context, n *notify.Service, log *slog.Logger) {
	loop.Every(ctx, deliverEvery, log, loop.Job{Name: "gửi webhook", Do: loop.Drain(1, n.Deliver)})
}

// Autopay chạy các lịch tự nạp cho tới khi ctx bị huỷ. Tách khỏi Run vì mỗi lần trừ thẻ có thể mất nửa phút.
func Autopay(ctx context.Context, svc *payment.Service, log *slog.Logger) {
	loop.Every(ctx, autopayEvery, log, loop.Job{Name: "tự nạp", Do: once(svc.RunAutopays)})
}

// Refunds gửi và tra các lần hoàn tiền cho tới khi ctx bị huỷ.
func Refunds(ctx context.Context, svc *payment.Service, log *slog.Logger) {
	loop.Every(ctx, refundEvery, log, loop.Job{Name: "hoàn tiền", Do: once(svc.RunRefunds)})
}

// Run chặn cho tới khi ctx bị huỷ.
func Run(ctx context.Context, svc *payment.Service, rec *recon.Service, reconAt time.Duration, log *slog.Logger) {
	poll := payment.DefaultPollPolicy
	loop.Every(ctx, pollEvery, log,
		loop.Job{Name: "bộ quét", Do: loop.Drain(poll.Batch, func(ctx context.Context) (int, error) { return svc.PollPending(ctx, poll) })},
		loop.Job{Name: "đóng thanh toán quá hạn", Do: loop.Drain(100, svc.ExpirePayments)},
		loop.Job{Name: "ẩn danh dữ liệu quá hạn", Do: loop.Drain(payment.AnonymizeBatch, svc.Anonymize)},
		loop.Job{Name: "ghi nhận phí", Do: svc.RunBilling},
		loop.Job{Name: "đóng cửa hàng", Do: svc.RunClosing},
		loop.Job{Name: "dọn dữ liệu tạm", Do: svc.Clean},
		loop.Job{Name: "lịch đối soát", Do: func(ctx context.Context) error { return rec.Tick(ctx, time.Now(), reconAt) }})
}

func once(do func(context.Context) (int, error)) func(context.Context) error {
	return func(ctx context.Context) error { _, err := do(ctx); return err }
}
