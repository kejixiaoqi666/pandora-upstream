package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func testRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	return mr, rdb
}

func TestPerMinuteThirdRequestRejected(t *testing.T) {
	_, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := PerMinute("test_min", 2)

	for i := 0; i < 2; i++ {
		if err := lim.Allow(ctx, rule, "k1"); err != nil {
			t.Fatalf("第 %d 次应放行: %v", i+1, err)
		}
	}
	err := lim.Allow(ctx, rule, "k1")
	if err == nil {
		t.Fatal("第 3 次应被拒")
	}
	e := errs.As(err)
	if e.Code != errs.RateLimited {
		t.Fatalf("code=%s", e.Code)
	}
	if e.RetryAfterSeconds < 1 {
		t.Fatalf("RetryAfterSeconds=%d", e.RetryAfterSeconds)
	}
}

func TestDifferentKeysIndependent(t *testing.T) {
	_, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := PerMinute("test_keys", 1)

	if err := lim.Allow(ctx, rule, "a"); err != nil {
		t.Fatal(err)
	}
	if err := lim.Allow(ctx, rule, "b"); err != nil {
		t.Fatal(err)
	}
	if err := lim.Allow(ctx, rule, "a"); err == nil {
		t.Fatal("key a 第二次应被拒")
	}
}

func TestRedisDownNonStrictAllows(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := PerMinute("test_loose", 1)

	mr.Close()
	if err := lim.Allow(ctx, rule, "x"); err != nil {
		t.Fatalf("非 Strict 应放行: %v", err)
	}
}

func TestRedisDownStrictUnavailable(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := PerMinute("test_strict", 1).StrictMode()

	mr.Close()
	err := lim.Allow(ctx, rule, "x")
	if err == nil {
		t.Fatal("Strict 应拒绝")
	}
	e := errs.As(err)
	if e.Code != errs.Unavailable {
		t.Fatalf("code=%s", e.Code)
	}
}

func TestMiddlewareSkipsWhenKeyFalse(t *testing.T) {
	_, rdb := testRedis(t)
	lim := New(rdb)
	gin.SetMode(gin.TestMode)

	rule := PerMinute("mw_skip", 1)
	h := lim.Middleware(
		Dimension{
			Rule: rule,
			Key:  func(c *gin.Context) (string, bool) { return "", false },
		},
		Dimension{
			Rule: rule,
			Key:  func(c *gin.Context) (string, bool) { return "always", true },
		},
	)

	r := gin.New()
	r.Use(httpx.Errors())
	r.GET("/x", h, func(c *gin.Context) { c.Status(http.StatusOK) })

	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.ServeHTTP(w, req)
		if i == 0 && w.Code != http.StatusOK {
			t.Fatalf("第一次 status=%d", w.Code)
		}
		if i == 1 && w.Code == http.StatusOK {
			t.Fatal("第二次应被限流")
		}
	}
}

func TestCooldownAndStrictMode(t *testing.T) {
	r := Cooldown("cd", 10)
	if r.Limit.Rate != 1 || r.Limit.Burst != 1 {
		t.Fatal("Cooldown 限流参数")
	}
	r2 := PerMinute("x", 3).StrictMode()
	if !r2.Strict {
		t.Fatal("StrictMode")
	}
}

func TestAllowRedisErrorWrapped(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := PerWindow("w", 5, 60).StrictMode()
	mr.Close()
	err := lim.Allow(ctx, rule, "k")
	if err == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("%v", err)
	}
}

func TestFixedWindowStrictCap(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()
	rule := FixedWindow("fw", 5, 24*time.Hour)
	for i := 0; i < 5; i++ {
		if err := lim.Allow(ctx, rule, "k"); err != nil {
			t.Fatalf("第 %d 次应放行: %v", i+1, err)
		}
	}
	// GCRA 会在回补后再放行；固定窗口在整个窗口内都拒绝
	mr.FastForward(23 * time.Hour)
	err := lim.Allow(ctx, rule, "k")
	if err == nil || errs.As(err).Code != errs.RateLimited {
		t.Fatalf("第 6 次应被拒: %v", err)
	}
	if ra := errs.As(err).RetryAfterSeconds; ra < 3500 || ra > 3600 {
		t.Fatalf("RetryAfter %d，应约为窗口剩余的 1 小时", ra)
	}
	mr.FastForward(time.Hour + time.Second)
	if err := lim.Allow(ctx, rule, "k"); err != nil {
		t.Fatalf("窗口过后应重新计数: %v", err)
	}
	if err := lim.Allow(ctx, rule, "other"); err != nil {
		t.Fatalf("不同键互不影响: %v", err)
	}
}

func TestFixedWindowRedisDown(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	mr.Close()
	if err := lim.Allow(context.Background(), FixedWindow("fw", 1, time.Hour), "k"); err != nil {
		t.Fatalf("非严格应放行: %v", err)
	}
	err := lim.Allow(context.Background(), FixedWindow("fw", 1, time.Hour).StrictMode(), "k")
	if err == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("严格应回 Unavailable: %v", err)
	}
}

func TestCanceledAllowDoesNotFallback(t *testing.T) {
	_, rdb := testRedis(t)
	lim := New(rdb)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for _, rule := range []Rule{
		PerMinute("canceled_gcra", 1),
		FixedWindow("canceled_fixed", 1, time.Minute),
	} {
		err := lim.Allow(ctx, rule, "key")
		if err == nil {
			t.Fatalf("%s: canceled request must not fall through", rule.Name)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: error=%v must preserve context.Canceled", rule.Name, err)
		}
		if got := errs.As(err).Code; got != errs.Unavailable {
			t.Fatalf("%s: code=%s, want %s", rule.Name, got, errs.Unavailable)
		}
	}
}

func TestCanceledMiddlewareStopsRemainingDimensions(t *testing.T) {
	_, rdb := testRedis(t)
	lim := New(rdb)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	secondKeyCalls := 0
	h := lim.Middleware(
		Dimension{Rule: PerMinute("canceled_first", 1), Key: func(*gin.Context) (string, bool) {
			return "first", true
		}},
		Dimension{Rule: PerMinute("canceled_second", 1), Key: func(*gin.Context) (string, bool) {
			secondKeyCalls++
			return "second", true
		}},
	)

	e := gin.New()
	e.Use(httpx.Errors(), h)
	handlerCalled := false
	e.GET("/x", func(c *gin.Context) {
		handlerCalled = true
		c.Status(http.StatusNoContent)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
	e.ServeHTTP(w, req)

	if handlerCalled {
		t.Fatal("canceled request must not reach handler")
	}
	if secondKeyCalls != 0 {
		t.Fatalf("second dimension key called %d times", secondKeyCalls)
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", w.Code)
	}
}

// scriptedHook 让每条 Redis 命令按剧本返回：先计数，cancel 非空时先取消 ctx（模拟命令执行中请求被取消），再返回 err。
type scriptedHook struct {
	err    error
	cancel context.CancelFunc
	calls  *int
}

func (h scriptedHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h scriptedHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(context.Context, redis.Cmder) error {
		*h.calls++
		if h.cancel != nil {
			h.cancel()
		}
		return h.err
	}
}

func (h scriptedHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// policyRules 返回两种形状的规则（GCRA、固定窗口），strict 为真时都是严格规则。
func policyRules(strict bool) []Rule {
	rules := []Rule{PerMinute("policy_gcra", 1), FixedWindow("policy_fixed", 1, time.Minute)}
	if strict {
		for i := range rules {
			rules[i] = rules[i].StrictMode()
		}
	}
	return rules
}

// 只有「请求已被客户端取消」才不走 Redis 故障策略；请求到期、请求没取消而依赖报取消，
// 普通规则照旧放行并告警，严格规则照旧拒绝。
func TestContextErrorsFollowRedisFailurePolicy(t *testing.T) {
	const warnMsg = "限流 Redis 不可用，非严格模式放行"
	cases := []struct {
		name         string
		newCtx       func(context.Context) (context.Context, context.CancelFunc)
		hookErr      error
		cancelInCall bool
		wantCalls    int
		clientCancel bool
	}{
		{
			name: "请求已取消",
			newCtx: func(base context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(base)
				cancel()
				return ctx, cancel
			},
			hookErr:      context.Canceled,
			wantCalls:    0,
			clientCancel: true,
		},
		{
			name:         "命令执行中请求被取消",
			newCtx:       func(base context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(base) },
			hookErr:      fmt.Errorf("redis: %w", context.Canceled),
			cancelInCall: true,
			wantCalls:    1,
			clientCancel: true,
		},
		{
			name: "请求已到期",
			newCtx: func(base context.Context) (context.Context, context.CancelFunc) {
				return context.WithDeadline(base, time.Now().Add(-time.Second))
			},
			hookErr:   fmt.Errorf("redis: %w", context.DeadlineExceeded),
			wantCalls: 1,
		},
		{
			name:      "请求没取消而依赖报取消",
			newCtx:    func(base context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(base) },
			hookErr:   context.Canceled,
			wantCalls: 1,
		},
	}
	for _, tc := range cases {
		for _, strict := range []bool{false, true} {
			for _, rule := range policyRules(strict) {
				t.Run(fmt.Sprintf("%s/%s/strict=%v", tc.name, rule.Name, strict), func(t *testing.T) {
					core, logs := observer.New(zap.WarnLevel)
					ctx, cancel := tc.newCtx(plog.With(context.Background(), zap.New(core)))
					defer cancel()
					hook := scriptedHook{err: tc.hookErr, calls: new(int)}
					if tc.cancelInCall {
						hook.cancel = cancel
					}
					_, rdb := testRedis(t)
					rdb.AddHook(hook)

					err := New(rdb).Allow(ctx, rule, "k")

					if *hook.calls != tc.wantCalls {
						t.Fatalf("Redis 调用 %d 次，想要 %d 次", *hook.calls, tc.wantCalls)
					}
					warns := logs.FilterMessage(warnMsg).Len()
					switch {
					case tc.clientCancel:
						if err == nil || !errors.Is(err, context.Canceled) || errs.As(err).Code != errs.Unavailable {
							t.Fatalf("客户端取消应回 Unavailable 并保留 context.Canceled: %v", err)
						}
						if warns != 0 {
							t.Fatalf("客户端取消不该告警，得到 %d 条", warns)
						}
					case strict:
						if err == nil || !errors.Is(err, tc.hookErr) || errs.As(err).Code != errs.Unavailable {
							t.Fatalf("严格规则应回 Unavailable 并保留原错误: %v", err)
						}
						if warns != 0 {
							t.Fatalf("严格规则拒绝时不走放行告警，得到 %d 条", warns)
						}
					default:
						if err != nil {
							t.Fatalf("普通规则应放行: %v", err)
						}
						if warns != 1 {
							t.Fatalf("普通规则放行时应告警 1 条，得到 %d 条", warns)
						}
					}
				})
			}
		}
	}
}

// Redis 断了时普通规则的放行要计数（系统状态页据此显示降级），严格规则拒绝、正常判定都不算。
func TestRedisDownFallbacksCounted(t *testing.T) {
	mr, rdb := testRedis(t)
	lim := New(rdb)
	ctx := context.Background()

	if err := lim.Allow(ctx, PerMinute("ok", 5), "x"); err != nil {
		t.Fatal(err)
	}
	if n, last := lim.Fallbacks(); n != 0 || !last.IsZero() {
		t.Fatalf("Redis 正常时不该计数：%d %v", n, last)
	}

	mr.Close()
	_ = lim.Allow(ctx, PerMinute("strict", 1).StrictMode(), "x")
	if n, _ := lim.Fallbacks(); n != 0 {
		t.Fatalf("严格规则拒绝不算放行：%d", n)
	}
	before := time.Now()
	_ = lim.Allow(ctx, PerMinute("loose", 1), "x")
	_ = lim.Allow(ctx, FixedWindow("fw", 1, time.Hour), "x")
	n, last := lim.Fallbacks()
	if n != 2 {
		t.Fatalf("GCRA 与固定窗口各放行一次，应为 2：%d", n)
	}
	if last.Before(before) {
		t.Fatalf("最近一次时间没更新：%v", last)
	}
}
