package frawwire

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSignalWebSocketAuthenticatedAndWrongProof(t *testing.T) {
	var calls atomic.Int32
	h := NewSignalHandler(func(id string) (string, bool) { return "public-password-fixture", id == "fixture" },
		func(ctx context.Context, id, offer string) (string, error) {
			if !SignalCredentialMatches(ctx, "public-password-fixture") || id != "fixture" || offer != "offer" {
				t.Error("信令传递改变了认证事实")
			}
			calls.Add(1)
			return "answer", nil
		})
	server := httptest.NewTLSServer(h)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	answer, err := ExchangeSignalWebSocket(ctx, server.Client(), server.URL, "fixture", "public-password-fixture", "offer")
	if err != nil || answer != "answer" {
		t.Fatalf("answer=%q err=%v", answer, err)
	}
	if _, err := ExchangeSignalWebSocket(ctx, server.Client(), server.URL, "fixture", "wrong-public-password-fixture", "offer"); err == nil {
		t.Fatal("错误口令成功")
	}
	if calls.Load() != 1 {
		t.Fatalf("会话建立次数=%d", calls.Load())
	}
}

func TestSignalWebSocketRejectsInvalidMessages(t *testing.T) {
	var accepted atomic.Int32
	server := httptest.NewTLSServer(NewSignalHandler(func(string) (string, bool) { return "fixture", true },
		func(context.Context, string, string) (string, error) { accepted.Add(1); return "answer", nil }))
	defer server.Close()
	for _, tc := range []struct {
		name string
		typ  websocket.MessageType
		body string
	}{
		{"binary", websocket.MessageBinary, `{"version":1}`},
		{"duplicate", websocket.MessageText, `{"version":1,"version":1}`},
		{"unknown", websocket.MessageText, `{"version":1,"unknown":true}`},
		{"oversized", websocket.MessageText, strings.Repeat("x", maxSignalBody+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, server.URL+"/signal", &websocket.DialOptions{HTTPClient: server.Client(), Subprotocols: []string{signalWebSocketProtocol}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.CloseNow() }()
			_ = conn.Write(ctx, tc.typ, []byte(tc.body))
			if _, _, err := conn.Read(ctx); err == nil {
				t.Fatal("非法首帧被接受")
			} else if ctx.Err() != nil {
				t.Fatal("服务端没有拒绝非法首帧，只等到了测试截止")
			}
		})
	}
	if accepted.Load() != 0 {
		t.Fatal("非法首帧触发会话建立")
	}
}

func TestSignalWebSocketRejectsRedirectAndOrigin(t *testing.T) {
	var forwarded atomic.Bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { forwarded.Store(true); w.WriteHeader(404) }))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	if _, err := ExchangeSignalWebSocket(t.Context(), source.Client(), source.URL, "fixture", "fixture", "offer"); err == nil || forwarded.Load() {
		t.Fatal("WebSocket 信令跟随重定向")
	}
	server := httptest.NewTLSServer(NewSignalHandler(nil, nil))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"/signal", &websocket.DialOptions{HTTPClient: server.Client(), Subprotocols: []string{signalWebSocketProtocol}, HTTPHeader: http.Header{"Origin": []string{"https://other.example.test"}}})
	if conn != nil {
		_ = conn.CloseNow()
	}
	if err == nil {
		t.Fatal("跨来源信令被接受")
	}
}
