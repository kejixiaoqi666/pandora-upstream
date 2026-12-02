package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// 真实 go-redis 客户端：唯一的连接被占住，请求在排队等连接时被客户端取消。驱动给出的就是 context.Canceled，
// 要被当成客户端取消——不当 Redis 故障放行，也不打告警；两种规则形状（GCRA、固定窗口）都一样。
func TestCanceledWhileWaitingForPoolConn(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), PoolSize: 1, MaxRetries: -1, PoolTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = rdb.Close() })

	// 占住唯一的连接：BLPOP 一直阻塞，直到测试结束关掉客户端
	go rdb.BLPop(context.Background(), 0, "never")
	deadline := time.Now().Add(2 * time.Second)
	for s := rdb.PoolStats(); s.TotalConns != 1 || s.IdleConns != 0; s = rdb.PoolStats() {
		if time.Now().After(deadline) {
			t.Fatal("唯一的连接没被占住")
		}
		time.Sleep(5 * time.Millisecond)
	}

	lim := New(rdb)
	for _, rule := range []Rule{PerMinute("pool_gcra", 1), FixedWindow("pool_fixed", 1, time.Minute)} {
		t.Run(rule.Name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			ctx, cancel := context.WithCancel(plog.With(context.Background(), zap.New(core)))
			defer cancel()
			time.AfterFunc(50*time.Millisecond, cancel)

			start := time.Now()
			err := lim.Allow(ctx, rule, "k")
			if err == nil {
				t.Fatal("排队等连接时被取消，不该放行")
			}
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Fatalf("取消后 %v 才返回，等到了连接池超时", elapsed)
			}
			if !errors.Is(err, context.Canceled) || errs.As(err).Code != errs.Unavailable {
				t.Fatalf("应回 Unavailable 并保留 context.Canceled: %T %v", err, err)
			}
			if n := logs.Len(); n != 0 {
				t.Fatalf("客户端取消不该告警，得到 %d 条: %v", n, logs.All())
			}
		})
	}
}
