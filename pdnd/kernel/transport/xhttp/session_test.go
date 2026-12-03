package xhttp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// TestXHTTPPacketConnReadDeadline（审查 X7）：会话型连接的读截止要生效，清掉已设的
// 截止视为认证完成（只触发一次）。
func TestXHTTPPacketConnReadDeadline(t *testing.T) {
	up, _ := NewPacketQueue(4)
	down, _ := NewPacketQueue(4)
	conn := NewPacketConn(context.Background(), &PacketDuplex{Uplink: up, Downlink: down})
	auths := 0
	conn.SetOnAuth(func() { auths++ })
	_ = conn.SetReadDeadline(time.Time{}) // 没设过截止：不算认证
	_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	start := time.Now()
	if _, err := conn.Read(make([]byte, 8)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("读截止没生效：%v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("读截止用了 %v", took)
	}
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_ = conn.SetReadDeadline(time.Time{})
	if auths != 1 {
		t.Fatalf("认证回调触发了 %d 次", auths)
	}
}

// TestXHTTPGetUplinkPackets（审查 X6）：uplink_http_method=GET 时，带序号的 GET 是
// 上行包、负载在请求头或 Cookie 里；原先显式 packet-up 节点把所有 GET 都当下行，
// 上行全坏。
func TestXHTTPGetUplinkPackets(t *testing.T) {
	for _, mode := range []string{"packet-up", "auto"} {
		for _, placement := range []string{"header", "cookie"} {
			c, err := ParseConfig(map[string]any{"path": "/x", "mode": mode, "uplink_http_method": "GET", "uplink_data_placement": placement})
			if err != nil {
				t.Fatal(err)
			}
			var got Session
			server := Server{Config: c, Handler: func(_ context.Context, s Session) error { got = s; return nil }}
			payload := bytes.Repeat([]byte("get-uplink|"), 40)
			encoded := base64.RawURLEncoding.EncodeToString(payload)
			req := httptest.NewRequest(http.MethodGet, "https://edge.example/x/s1/3/", nil)
			half := len(encoded) / 2
			if placement == "header" {
				req.Header.Set("data-0", encoded[:half])
				req.Header.Set("data-1", encoded[half:])
			} else {
				req.AddCookie(&http.Cookie{Name: "data_0", Value: encoded[:half]})
				req.AddCookie(&http.Cookie{Name: "data_1", Value: encoded[half:]})
			}
			server.ServeHTTP(httptest.NewRecorder(), req)
			if got.Kind != RequestPacket || got.Seq != "3" || !bytes.Equal(got.Payload, payload) {
				t.Fatalf("%s/%s：kind=%d seq=%q payload=%q", mode, placement, got.Kind, got.Seq, got.Payload)
			}
			server.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "https://edge.example/x/s1/", nil))
			if got.Kind != RequestDownlink {
				t.Fatalf("%s/%s：不带序号的 GET 应是下行，得到 %d", mode, placement, got.Kind)
			}
		}
	}
	if _, err := ParseConfig(map[string]any{"path": "/x", "uplink_http_method": "GET"}); err == nil {
		t.Fatal("GET 上行配 body 放置应被拒")
	}
}
