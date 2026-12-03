package handler

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// challengeFake 记下挑战接口交到 service 的调用：来源 IP 与次数。
type challengeFake struct {
	Service
	configs int
	solved  []string
}

func (f *challengeFake) ChallengeConfig(context.Context) (string, string, bool, error) {
	f.configs++
	return "turnstile", "site-key", true, nil
}

func (f *challengeFake) SolveChallenge(_ context.Context, ip, _ string) error {
	f.solved = append(f.solved, ip)
	return nil
}

// newChallengeEngine 照 serve.go 的 newEngine 认来源：只信 X-Real-IP，由 RequestID 中间件写进 reqmeta。
// admin 为真时按后台引擎注册，否则按用户端引擎注册；两边都该挂同一套限流。
func newChallengeEngine(t *testing.T, f *challengeFake, admin bool) (*gin.Engine, *miniredis.Miniredis) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	e := gin.New()
	e.TrustedPlatform = "X-Real-IP"
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{RequireAuth: pass, Idempotency: func(string) gin.HandlerFunc { return pass }, Switch: func(string) gin.HandlerFunc { return pass }}
	h := New(f, ratelimit.New(rdb))
	if admin {
		h.RegisterAdmin(e.Group("/v1"), kit)
	} else {
		h.RegisterPublic(e.Group("/v1"), kit)
	}
	return e, mr
}

func doChallenge(e *gin.Engine, method, ip, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/v1/guard/challenge", bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Real-IP", ip)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func engineName(admin bool) string {
	if admin {
		return "后台引擎"
	}
	return "用户端引擎"
}

func TestChallengeConfigIsRateLimitedPerSource(t *testing.T) {
	for _, admin := range []bool{false, true} {
		t.Run(engineName(admin), func(t *testing.T) {
			f := &challengeFake{}
			e, _ := newChallengeEngine(t, f, admin)
			for i := 1; i <= challengeConfigPerMin; i++ {
				if w := doChallenge(e, http.MethodGet, "198.51.100.7", ""); w.Code != http.StatusOK {
					t.Fatalf("第 %d 次应放行，得到 %d %s", i, w.Code, w.Body)
				}
			}
			w := doChallenge(e, http.MethodGet, "198.51.100.7", "")
			poolExpectErr(t, w, errs.RateLimited, "")
			if w.Header().Get("Retry-After") == "" {
				t.Fatal("超限应带 Retry-After")
			}
			if f.configs != challengeConfigPerMin {
				t.Fatalf("超限的请求不该读配置：读了 %d 次，上限 %d", f.configs, challengeConfigPerMin)
			}
			// 别的来源各有各的额度
			if w := doChallenge(e, http.MethodGet, "198.51.100.8", ""); w.Code != http.StatusOK {
				t.Fatalf("别的来源不该受影响，得到 %d", w.Code)
			}
		})
	}
}

func TestChallengeSolveIsRateLimitedPerSource(t *testing.T) {
	for _, admin := range []bool{false, true} {
		t.Run(engineName(admin), func(t *testing.T) {
			f := &challengeFake{}
			e, _ := newChallengeEngine(t, f, admin)
			for i := 1; i <= challengeSolvePerMin; i++ {
				if w := doChallenge(e, http.MethodPost, "198.51.100.7", `{"token":"t"}`); w.Code != http.StatusNoContent {
					t.Fatalf("第 %d 次应放行，得到 %d %s", i, w.Code, w.Body)
				}
			}
			poolExpectErr(t, doChallenge(e, http.MethodPost, "198.51.100.7", `{"token":"t"}`), errs.RateLimited, "")
			// 超限的请求连请求体都不看：格式不对的也是 429，不会漏到令牌核对
			poolExpectErr(t, doChallenge(e, http.MethodPost, "198.51.100.7", `not json`), errs.RateLimited, "")
			if len(f.solved) != challengeSolvePerMin {
				t.Fatalf("超限的请求不该去核对令牌：核对了 %d 次，上限 %d", len(f.solved), challengeSolvePerMin)
			}
		})
	}
}

// IPv6 来源手里有一整段地址：每个地址各自的每分钟额度挡不住它，要靠按网段（/48）的那一条。
func TestChallengeSolveIsRateLimitedPerNetwork(t *testing.T) {
	f := &challengeFake{}
	e, _ := newChallengeEngine(t, f, false)
	for i := 1; i <= challengeSolveNetPer10Min; i++ {
		ip := fmt.Sprintf("2001:db8:1:%x::1", i) // 同一个 /48 里每次换一个 /64
		if w := doChallenge(e, http.MethodPost, ip, `{"token":"t"}`); w.Code != http.StatusNoContent {
			t.Fatalf("第 %d 次应放行，得到 %d %s", i, w.Code, w.Body)
		}
	}
	poolExpectErr(t, doChallenge(e, http.MethodPost, "2001:db8:1:ffff::1", `{"token":"t"}`), errs.RateLimited, "")
	if len(f.solved) != challengeSolveNetPer10Min {
		t.Fatalf("同一网段核对了 %d 次，上限 %d", len(f.solved), challengeSolveNetPer10Min)
	}
	if w := doChallenge(e, http.MethodPost, "2001:db8:2::1", `{"token":"t"}`); w.Code != http.StatusNoContent {
		t.Fatalf("别的网段不该受影响，得到 %d", w.Code)
	}
}

// 放行谁只看引擎认的来源地址：请求体与 X-Forwarded-For 里写的地址都不算数。
func TestChallengeSolveUsesTrustedSourceOnly(t *testing.T) {
	f := &challengeFake{}
	e, _ := newChallengeEngine(t, f, false)
	if w := doChallenge(e, http.MethodPost, "198.51.100.7", `{"token":"t"}`, "X-Forwarded-For", "203.0.113.9"); w.Code != http.StatusNoContent {
		t.Fatalf("得到 %d %s", w.Code, w.Body)
	}
	if len(f.solved) != 1 || f.solved[0] != "198.51.100.7" {
		t.Fatalf("交给 service 的来源应是 X-Real-IP，得到 %v", f.solved)
	}
	poolExpectErr(t, doChallenge(e, http.MethodPost, "198.51.100.7", `{"token":"t","ip":"203.0.113.9"}`), errs.BadRequest, "")
	if len(f.solved) != 1 {
		t.Fatalf("带了多余字段的请求不该到 service：%v", f.solved)
	}
}

// Redis 不可用：交令牌一律拒绝（严格模式，不能变成不限次数地问服务商）；读配置照常放行。
func TestChallengeLimitWhenRedisDown(t *testing.T) {
	f := &challengeFake{}
	e, mr := newChallengeEngine(t, f, false)
	mr.Close()
	poolExpectErr(t, doChallenge(e, http.MethodPost, "198.51.100.7", `{"token":"t"}`), errs.Unavailable, "")
	if len(f.solved) != 0 {
		t.Fatalf("限流不可用时不该去核对令牌：%v", f.solved)
	}
	if w := doChallenge(e, http.MethodGet, "198.51.100.7", ""); w.Code != http.StatusOK {
		t.Fatalf("读配置在限流不可用时应放行，得到 %d %s", w.Code, w.Body)
	}
}
