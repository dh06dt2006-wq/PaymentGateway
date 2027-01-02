package loop

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestEvery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var out bytes.Buffer
		left, runs, start := 25, 0, time.Now()
		Every(ctx, time.Minute, slog.New(slog.NewTextHandler(&out, nil)),
			Job{"việc hỏng", func(context.Context) error { return errors.New("sập") }},
			Job{"việc đều", Drain(10, func(context.Context) (int, error) {
				n := min(left, 10)
				left -= n
				return n, nil
			})},
			Job{"việc cuối", func(context.Context) error {
				if runs++; runs == 3 {
					cancel()
					return errors.New("đang tắt")
				}
				return nil
			}})
		if left != 0 || runs != 3 || time.Since(start) != 2*time.Minute {
			t.Error(left, runs, time.Since(start))
		}
		if s := out.String(); strings.Count(s, "việc hỏng lỗi") != 3 || strings.Contains(s, "đang tắt") {
			t.Error(s)
		}
	})
}
