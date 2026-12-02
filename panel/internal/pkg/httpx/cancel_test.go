package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// 生产里的中间件链：Timeout 会把请求 ctx 换成自己的子 ctx，并在返回时 cancel 它。
// 下面两条用这条完整的链，证明取消的判断看的是进入 Timeout 之前的请求 ctx。

// 客户端在处理中途断开：处理器返回的取消错误只记 Debug，访问日志的 request_end 为 canceled，不出 ERROR。
func TestClientCancelThroughTimeoutIsClassified(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors(), Timeout(time.Minute, nil))
	started := make(chan struct{})
	e.GET("/slow", func(c *gin.Context) {
		close(started)
		<-c.Request.Context().Done()
		Fail(c, errs.Wrap(errs.Unavailable, c.Request.Context().Err()))
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slow", nil).WithContext(ctx))

	if failed := logs.FilterMessage("request failed").All(); len(failed) != 0 {
		t.Fatalf("client-canceled request emitted error log: %v", failed)
	}
	if canceled := logs.FilterMessage("request canceled").All(); len(canceled) != 1 || canceled[0].Level != zap.DebugLevel {
		t.Fatalf("canceled logs=%v, want one debug entry", canceled)
	}
	if access := logs.FilterMessage("access").All(); len(access) != 1 || access[0].ContextMap()["request_end"] != "canceled" {
		t.Fatalf("access entries=%v, want request_end=canceled", access)
	}
}

// 客户端没断开，处理器自己派生的 ctx 被自己取消、返回了 context.Canceled：这是内部故障，仍按 ERROR 记，不能被当成客户端取消。
// 若判断误用 Timeout 返回后已被 defer cancel 的子 ctx，这条会被吞成 Debug。
func TestSelfCanceledErrorStaysErrorThroughTimeout(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.New(core)), AccessLog(), Errors(), Timeout(time.Minute, nil))
	e.GET("/self", func(c *gin.Context) {
		own, cancel := context.WithCancel(c.Request.Context())
		cancel()
		Fail(c, errs.Wrap(errs.Internal, own.Err()))
	})

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/self", nil))

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", w.Code)
	}
	if failed := logs.FilterMessage("request failed").All(); len(failed) != 1 || failed[0].Level != zap.ErrorLevel {
		t.Fatalf("failure logs=%v, want one error entry", failed)
	}
	if canceled := logs.FilterMessage("request canceled").All(); len(canceled) != 0 {
		t.Fatalf("self-canceled error was treated as client cancellation: %v", canceled)
	}
	if access := logs.FilterMessage("access").All(); len(access) != 1 || access[0].ContextMap()["request_end"] != "completed" {
		t.Fatalf("access entries=%v, want request_end=completed", access)
	}
}
