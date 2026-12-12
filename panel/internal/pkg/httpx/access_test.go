package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestAccessLogRequestStats(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog())
	e.GET("/x", func(c *gin.Context) {
		st := reqstats.From(c.Request.Context())
		st.AddSQL(2 * time.Millisecond)
		st.AddSQL(2 * time.Millisecond)
		st.AddRedis(3)
		OK(c, gin.H{})
	})

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	entries := logs.FilterMessage("access").All()
	if len(entries) != 1 {
		t.Fatalf("expected 1 access log, got %d", len(entries))
	}
	m := entries[0].ContextMap()
	if m["sql_n"] != int64(2) {
		t.Fatalf("sql_n: got %v want 2", m["sql_n"])
	}
	if m["sql_ms"] != float64(4) {
		t.Fatalf("sql_ms: got %v want 4", m["sql_ms"])
	}
	if m["redis_n"] != int64(3) {
		t.Fatalf("redis_n: got %v want 3", m["redis_n"])
	}
}

func TestAccessLogRequestStatsZero(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog())
	e.GET("/y", func(c *gin.Context) {
		OK(c, gin.H{})
	})

	req := httptest.NewRequest(http.MethodGet, "/y", nil)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	entries := logs.FilterMessage("access").All()
	if len(entries) != 1 {
		t.Fatalf("expected 1 access log, got %d", len(entries))
	}
	m := entries[0].ContextMap()
	if m["sql_n"] != int64(0) {
		t.Fatalf("sql_n: got %v want 0", m["sql_n"])
	}
	if m["sql_ms"] != float64(0) {
		t.Fatalf("sql_ms: got %v want 0", m["sql_ms"])
	}
	if m["redis_n"] != int64(0) {
		t.Fatalf("redis_n: got %v want 0", m["redis_n"])
	}
}

func TestAccessLogAddsRequestEndCompleted(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog())
	e.GET("/x", func(c *gin.Context) { OK(c, gin.H{}) })

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))

	entries := logs.FilterMessage("access").All()
	if len(entries) != 1 || entries[0].ContextMap()["request_end"] != "completed" {
		t.Fatalf("access entries=%v, want request_end=completed", entries)
	}
}

func TestCanceledRequestIsDebugAndClassified(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors())
	e.GET("/cancel", func(c *gin.Context) {
		Fail(c, errs.Wrap(errs.Internal, context.Canceled))
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cancel", nil).WithContext(ctx))

	failed := logs.FilterMessage("request failed").All()
	if len(failed) != 0 {
		t.Fatalf("canceled request emitted error log: %v", failed)
	}
	canceled := logs.FilterMessage("request canceled").All()
	if len(canceled) != 1 || canceled[0].Level != zap.DebugLevel {
		t.Fatalf("canceled logs=%v, want one debug cancellation log", canceled)
	}
	access := logs.FilterMessage("access").All()
	if len(access) != 1 || access[0].ContextMap()["request_end"] != "canceled" {
		t.Fatalf("access entries=%v, want request_end=canceled", access)
	}
	// 客户端已断开，5xx 没人收到：访问行不再记 ERROR，仍保留一行 Info 供按 request_end 统计。
	if access[0].Level != zap.InfoLevel {
		t.Fatalf("canceled 5xx access level=%v, want info", access[0].Level)
	}
	// 没送到的 5xx 按 499 记，实际写出的码留在 resp_status（按 5xx 统计时不算它）。
	if m := access[0].ContextMap(); m["status"] != int64(499) || m["resp_status"] != int64(500) {
		t.Fatalf("canceled 5xx access status=%v resp_status=%v, want 499 / 500", m["status"], m["resp_status"])
	}
}

func TestDeadlineRequestIsClassified(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors(), Timeout(20*time.Millisecond, nil))
	e.GET("/deadline", func(c *gin.Context) {
		<-c.Request.Context().Done()
		Fail(c, errs.Wrap(errs.Internal, context.DeadlineExceeded))
	})

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/deadline", nil))
	if w.Code != http.StatusGatewayTimeout {
		t.Fatalf("status=%d, want 504", w.Code)
	}
	access := logs.FilterMessage("access").All()
	if len(access) != 1 || access[0].ContextMap()["request_end"] != "deadline" {
		t.Fatalf("access entries=%v, want request_end=deadline", access)
	}
	if failed := logs.FilterMessage("request failed").All(); len(failed) != 1 || failed[0].Level != zap.ErrorLevel {
		t.Fatalf("deadline failure logs=%v, want one error entry", failed)
	}
	// 到期是服务端的问题，访问行照旧记 ERROR，状态码照实记。
	if access[0].Level != zap.ErrorLevel {
		t.Fatalf("deadline access level=%v, want error", access[0].Level)
	}
	if m := access[0].ContextMap(); m["status"] != int64(504) || m["resp_status"] != nil {
		t.Fatalf("deadline access status=%v resp_status=%v, want 504 / absent", m["status"], m["resp_status"])
	}
}

func TestIndependentFailureRemainsErrorWhenCanceled(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors())
	e.GET("/failure", func(c *gin.Context) {
		Fail(c, errs.Wrap(errs.Unavailable, errors.New("redis unavailable")))
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/failure", nil).WithContext(ctx))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503", w.Code)
	}
	failed := logs.FilterMessage("request failed").All()
	if len(failed) != 1 || failed[0].Level != zap.ErrorLevel {
		t.Fatalf("failure logs=%v, want one error entry", failed)
	}
	access := logs.FilterMessage("access").All()
	if len(access) != 1 || access[0].ContextMap()["request_end"] != "canceled" {
		t.Fatalf("access entries=%v, want request_end=canceled", access)
	}
}

// 业务拒绝的访问行带错误码（每小时报错分组按「路由 + 码」归类）；5xx 不带，免得改了服务端报错的归类键。
func TestAccessLogCodeOnlyForRejections(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors())
	e.POST("/quote", func(c *gin.Context) { Fail(c, errs.New(errs.QuoteChanged)) })
	e.GET("/boom", func(c *gin.Context) { Fail(c, errors.New("db down")) })
	e.GET("/ok", func(c *gin.Context) { OK(c, struct{}{}) })
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/quote", nil),
		httptest.NewRequest(http.MethodGet, "/boom", nil),
		httptest.NewRequest(http.MethodGet, "/ok", nil),
		httptest.NewRequest(http.MethodGet, "/nowhere", nil),
	} {
		e.ServeHTTP(httptest.NewRecorder(), r)
	}
	got := map[string]any{}
	for _, l := range logs.FilterMessage("access").All() {
		m := l.ContextMap()
		got[m["route"].(string)+" "+http.StatusText(int(m["status"].(int64)))] = m["code"]
	}
	want := map[string]any{"/quote Conflict": "quote_changed", "/boom Internal Server Error": nil, "/ok OK": nil, "- Not Found": nil}
	if len(got) != len(want) {
		t.Fatalf("access lines=%v, want %v", got, want)
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s: code=%v, want %v", k, g, v)
		}
	}
}

// 带对了运维令牌的请求在访问行里记 ops=true（报错分组的碰壁、check.sh 的接口统计据它跳过我们自己的探测）；
// 令牌错或没带的不记，用户伪造不了。中间件顺序同 serve 的 newEngine：RequestID → OpsMark → AccessLog。
func TestAccessLogMarksOps(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef-ops"
	core, logs := observer.New(zap.InfoLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), OpsMark(tok), AccessLog())
	e.POST("/login", func(c *gin.Context) { Fail(c, errs.Invalid(map[string]string{"email": "必填"})) })
	for _, h := range []string{tok, tok + "x", ""} {
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		if h != "" {
			req.Header.Set(OpsHeader, h)
		}
		e.ServeHTTP(httptest.NewRecorder(), req)
	}
	entries := logs.FilterMessage("access").All()
	if len(entries) != 3 {
		t.Fatalf("access 行 %d 条，要 3", len(entries))
	}
	for i, want := range []any{true, nil, nil} {
		if got := entries[i].ContextMap()["ops"]; got != want {
			t.Errorf("第 %d 条 ops=%v，要 %v", i+1, got, want)
		}
	}
}
