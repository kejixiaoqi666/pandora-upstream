package errs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
)

func TestIsCanceled(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 0)
	defer deadlineCancel()

	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{name: "direct cancellation", ctx: canceledCtx, err: context.Canceled, want: true},
		{name: "wrapped cancellation", ctx: canceledCtx, err: fmt.Errorf("operation: %w", context.Canceled), want: true},
		{name: "errs wrapper cancellation", ctx: canceledCtx, err: Wrap(Unavailable, context.Canceled), want: true},
		{name: "active context", ctx: context.Background(), err: context.Canceled},
		{name: "deadline is not cancellation", ctx: deadlineCtx, err: context.DeadlineExceeded},
		{name: "unrelated error", ctx: canceledCtx, err: errors.New("redis unavailable")},
		{name: "nil context", err: context.Canceled},
		// pgx 取消落在写阶段的真实形状：net.OpError 包着 I/O 期限错误，再被 writeError 一类的包装带上
		{name: "io timeout after cancel", ctx: canceledCtx, err: fmt.Errorf("write failed: %w", &net.OpError{Op: "write", Err: os.ErrDeadlineExceeded}), want: true},
		{name: "io timeout while request alive", ctx: context.Background(), err: &net.OpError{Op: "write", Err: os.ErrDeadlineExceeded}},
		{name: "io timeout after deadline", ctx: deadlineCtx, err: &net.OpError{Op: "write", Err: os.ErrDeadlineExceeded}},
		{name: "io timeout without deadline sentinel", ctx: canceledCtx, err: fmt.Errorf("write failed: %w", &net.OpError{Op: "write", Err: errors.New("connection reset by peer")})},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCanceled(tt.ctx, tt.err); got != tt.want {
				t.Fatalf("IsCanceled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRetryableCodes(t *testing.T) {
	retry := map[Code]bool{RateLimited: true, Internal: true, Unavailable: true, Timeout: true, PaymentInProgress: true}
	for code := range specs {
		if got := New(code).Retryable(); got != retry[code] {
			t.Errorf("%s: retryable=%v", code, got)
		}
	}
}
