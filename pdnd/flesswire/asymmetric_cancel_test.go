package flesswire

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestAsymmetricMigrationQueuedCancellation(t *testing.T) {
	for _, mode := range []string{"request", "deadline", "close"} {
		t.Run(mode, func(t *testing.T) {
			up, peer := net.Pipe()
			defer peer.Close()
			client := &AsymmetricConn{directionStream: newDirectionStream(t.Context(), up, false, nil), migrateGate: make(chan struct{}, 1)}
			defer client.Close()
			client.migrateGate <- struct{}{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := context.Canceled
			if mode == "deadline" {
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer deadlineCancel()
				want = context.DeadlineExceeded
			}
			done := make(chan error, 1)
			go func() { done <- client.MigrateDownlink(ctx) }()
			switch mode {
			case "request":
				cancel()
			case "close":
				_ = client.Close()
			}
			select {
			case err := <-done:
				<-client.migrateGate
				if !errors.Is(err, want) && !(mode == "close" && errors.Is(err, net.ErrClosed)) {
					t.Fatalf("排队迁移取消=%v", err)
				}
			case <-time.After(time.Second):
				cancel()
				<-client.migrateGate
				t.Fatalf("等待上一轮迁移时不响应取消或关闭（取消后返回 %v）", <-done)
			}
			if mode != "close" && client.ctx.Err() != nil {
				t.Fatal("排队请求取消关闭了原逻辑会话")
			}
		})
	}
}
