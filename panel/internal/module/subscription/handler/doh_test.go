package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

const dohPathOK = "/a1b2c3d4e5f6/tok0123456789abcdef/dns-query"

func TestDoHGetAndPost(t *testing.T) {
	msg := []byte{0xbe, 0xef, 1, 0, 0, 1}
	f := &deliverySvc{dohOut: []byte("answer")}
	e := rootEngine(f)

	w := do(e, http.MethodGet, dohPathOK+"?dns="+base64.RawURLEncoding.EncodeToString(msg), "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/dns-message" || w.Body.String() != "answer" {
		t.Fatalf("GET: %d ct=%q body=%q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	if f.dohReq.Prefix != "a1b2c3d4e5f6" || f.dohReq.Token != "tok0123456789abcdef" || !bytes.Equal(f.dohReq.Msg, msg) {
		t.Fatalf("GET 入参: %+v", f.dohReq)
	}

	req := httptest.NewRequest(http.MethodPost, dohPathOK, bytes.NewReader(msg))
	req.Header.Set("Content-Type", "application/dns-message")
	w = httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !bytes.Equal(f.dohReq.Msg, msg) {
		t.Fatalf("POST: %d msg=%v", w.Code, f.dohReq.Msg)
	}
}

// 认证失败与「路径不存在」同一份响应：别的三段路径落到 NoRoute（生产引擎挂的 httpx.NoRoute），探测者分不出这条路径存在。
func TestDoHDeniedLooksLikeNoRoute(t *testing.T) {
	denied := rootEngine(&deliverySvc{dohErr: service.ErrPullDenied})
	denied.NoRoute(httpx.NoRoute)
	missing := rootEngine(&deliverySvc{})
	missing.NoRoute(httpx.NoRoute)
	dw := do(denied, http.MethodGet, dohPathOK+"?dns=AAAA", "")
	mw := do(missing, http.MethodGet, "/a1b2c3d4e5f6/tok0123456789abcdef/not-here", "")
	if dw.Code != http.StatusNotFound || dw.Code != mw.Code || dw.Header().Get("Content-Type") != mw.Header().Get("Content-Type") {
		t.Fatalf("denied=%d %q，missing=%d %q", dw.Code, dw.Body.String(), mw.Code, mw.Body.String())
	}
	de, me := decMap(t, dw)["error"].(map[string]any), decMap(t, mw)["error"].(map[string]any)
	if de["code"] != me["code"] || de["message"] != me["message"] {
		t.Fatalf("错误体不同: %v vs %v", de, me)
	}
	if strings.Contains(dw.Body.String(), "<h1>Not Found</h1>") {
		t.Fatal("不该回订阅的伪装页")
	}
}

func TestDoHErrors(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"报文不合法": {service.ErrBadDNS, http.StatusBadRequest},
		"限流":    {errs.New(errs.RateLimited), http.StatusTooManyRequests},
		"分发未装配": {service.ErrDeliveryUnavailable, http.StatusServiceUnavailable},
		"内部错误":  {errors.New("boom"), http.StatusNotFound},
	}
	for name, c := range cases {
		w := do(rootEngine(&deliverySvc{dohErr: c.err}), http.MethodGet, dohPathOK+"?dns=AAAA", "")
		if w.Code != c.code {
			t.Errorf("%s: %d，想要 %d", name, w.Code, c.code)
		}
		if name == "限流" && w.Header().Get("Retry-After") == "" {
			t.Errorf("限流要带 Retry-After")
		}
	}
}

func TestDoHOversizedQuery(t *testing.T) {
	f := &deliverySvc{dohErr: service.ErrBadDNS}
	w := do(rootEngine(f), http.MethodGet, dohPathOK+"?dns="+strings.Repeat("A", dohMaxQuery+1), "")
	if w.Code != http.StatusBadRequest || len(f.dohReq.Msg) != 0 {
		t.Fatalf("超长 dns 参数不该传给 service: %d msg=%d", w.Code, len(f.dohReq.Msg))
	}
}

func TestDoHCanceledErrorIsDebug(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	e := gin.New()
	e.Use(httpx.RequestID(zap.New(core)), httpx.Errors())
	New(&deliverySvc{dohErr: fmt.Errorf("resolve: %w", context.Canceled)}, nil, 0).RegisterRoot(e)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, dohPathOK+"?dns=AAAA", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	entries := logs.FilterMessage("私有 DoH 失败").All()
	if len(entries) != 1 || entries[0].Level != zap.DebugLevel {
		t.Fatalf("canceled DoH logs=%v, want one debug entry", entries)
	}
}

func TestDoHIndependentErrorIsError(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	e := gin.New()
	e.Use(httpx.RequestID(zap.New(core)), httpx.Errors())
	New(&deliverySvc{dohErr: errors.New("resolver unavailable")}, nil, 0).RegisterRoot(e)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, dohPathOK+"?dns=AAAA", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", w.Code)
	}
	entries := logs.FilterMessage("私有 DoH 失败").All()
	if len(entries) != 1 || entries[0].Level != zap.ErrorLevel {
		t.Fatalf("independent DoH logs=%v, want one error entry", entries)
	}
}
