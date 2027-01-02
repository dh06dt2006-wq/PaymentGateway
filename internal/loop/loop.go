// Package loop lặp các tác vụ nền.
package loop

import (
	"context"
	"log/slog"
	"time"
)

// Job là một việc làm định kỳ. Hỏng thì ghi lại với tên việc rồi thử lại ở lượt sau.
type Job struct {
	Name string
	Do   func(ctx context.Context) error
}

// Every làm các việc ngay rồi lặp lại mỗi d, cho tới khi ctx bị huỷ. Một việc hỏng không chặn các việc sau.
func Every(ctx context.Context, d time.Duration, log *slog.Logger, jobs ...Job) {
	t := time.NewTicker(d)
	defer t.Stop()
	for ctx.Err() == nil {
		for _, j := range jobs {
			if err := j.Do(ctx); err != nil && ctx.Err() == nil { // đang tắt thì lỗi là đương nhiên
				log.Error(j.Name+" lỗi", "err", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// Drain gọi do cho tới khi một lượt nhận ít hơn full việc, để hết việc tồn trước khi ngủ.
func Drain(full int, do func(ctx context.Context) (int, error)) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		for {
			if n, err := do(ctx); err != nil || n < full {
				return err
			}
		}
	}
}
