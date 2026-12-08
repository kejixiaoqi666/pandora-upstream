package kernel

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/transport/xhttp"

	"github.com/google/uuid"
)

// TestXHTTPSessionReapedWithoutDownlink（审查 X7）：会话建起来却始终没接上下行 GET
// 时按 xhttp.UnattachedGrace 回收，不等协议层 10 秒的请求头截止。
func TestXHTTPSessionReapedWithoutDownlink(t *testing.T) {
	old := xhttp.UnattachedGrace
	xhttp.UnattachedGrace = 200 * time.Millisecond
	defer func() { xhttp.UnattachedGrace = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	base, adapter := startAutoXHTTPVLESS(t, ctx, 7603, uuid.New())
	transport := h2cTestTransport(nil)
	defer transport.CloseIdleConnections()
	// 只发 seq 1：会话建起来，请求头永远不到。
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/xhttp/lonely/1/", bytes.NewReader([]byte("x")))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		left := adapter.xhttpBroker.Stats().Sessions
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("没接下行的会话 3 秒后还在（%d 个）", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
