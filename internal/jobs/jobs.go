// Package jobs chạy các tác vụ nền định kỳ.
package jobs

import (
	"context"
	"log/slog"
	"time"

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
	t := time.NewTicker(deliverEvery)
	defer t.Stop()
	for {
		for ctx.Err() == nil { // gửi hết tin tới hạn trước khi ngủ
			c, err := n.Deliver(ctx)
			if err != nil && ctx.Err() == nil {
				log.Error("gửi webhook lỗi", "err", err)
			}
			if err != nil || c == 0 {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Autopay chạy các lịch tự nạp cho tới khi ctx bị huỷ. Tách khỏi Run vì mỗi lần trừ thẻ có thể mất nửa phút.
func Autopay(ctx context.Context, svc *payment.Service, log *slog.Logger) {
	t := time.NewTicker(autopayEvery)
	defer t.Stop()
	for {
		if _, err := svc.RunAutopays(ctx); err != nil && ctx.Err() == nil {
			log.Error("tự nạp lỗi", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refunds gửi và tra các lần hoàn tiền cho tới khi ctx bị huỷ.
func Refunds(ctx context.Context, svc *payment.Service, log *slog.Logger) {
	t := time.NewTicker(refundEvery)
	defer t.Stop()
	for {
		if _, err := svc.RunRefunds(ctx); err != nil && ctx.Err() == nil {
			log.Error("hoàn tiền lỗi", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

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
		for {
			n, err := svc.ExpirePayments(ctx)
			if err != nil && ctx.Err() == nil {
				log.Error("đóng thanh toán quá hạn lỗi", "err", err)
			}
			if err != nil || n < 100 {
				break
			}
		}
		for {
			n, err := svc.Anonymize(ctx)
			if err != nil && ctx.Err() == nil {
				log.Error("ẩn danh dữ liệu quá hạn lỗi", "err", err)
			}
			if err != nil || n < payment.AnonymizeBatch {
				break
			}
		}
		if err := svc.RunBilling(ctx); err != nil && ctx.Err() == nil {
			log.Error("ghi nhận phí lỗi", "err", err)
		}
		if err := svc.RunClosing(ctx); err != nil && ctx.Err() == nil {
			log.Error("đóng cửa hàng lỗi", "err", err)
		}
		if err := svc.Clean(ctx); err != nil && ctx.Err() == nil {
			log.Error("dọn dữ liệu tạm lỗi", "err", err)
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
