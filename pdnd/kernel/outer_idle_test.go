package kernel

import (
	"context"
	"net"
	"testing"
	"time"

	mux "github.com/sagernet/sing-mux"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

// checkIdleOuterClosed 是复用一条外层连接的 TCP 客户端走的同一套：开着一条流时连接不关；流关掉、
// 空闲满 after 才关这一条；客户端收到关闭后下一个请求开新连接成功。dial 经客户端开一条到回声服务的流。
func checkIdleOuterClosed(t *testing.T, c *NativeCore, dial func() (net.Conn, error)) {
	t.Helper()
	const after = 600 * time.Millisecond
	stream, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	if err := echoOnce(stream, "held"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * after)
	if n := c.CloseIdleOuter(after); n != 0 {
		t.Fatalf("有在途子流的连接被关了 %d 条", n)
	}
	if err := echoOnce(stream, "still-held"); err != nil {
		t.Fatalf("在途的子流断了：%v", err)
	}
	_ = stream.Close()
	time.Sleep(after + after/2)
	if n := c.CloseIdleOuter(after); n != 1 {
		t.Fatalf("空闲满时限后关了 %d 条连接，期望 1", n)
	}
	// 本机回环上客户端几毫秒内就读到关闭；真实网络里这段是一个单程时延，期间开流会失败。
	time.Sleep(300 * time.Millisecond)
	next, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if err := echoOnce(next, "reconnected"); err != nil {
		t.Fatalf("关掉空闲连接后下一个请求失败：%v", err)
	}
}

// sing-box / mihomo 的 sing-mux 客户端（这里跑在 VLESS 上）：子流都走同一条复用连接。
func TestCloseIdleOuterSingMux(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 7402, UUID: "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b3a1"}
	c, port, _ := startLifecycleCore(t, lifecycleProto{name: "vless", raw: map[string]any{"network": "tcp"}}, []core.User{user})
	client, err := mux.NewClient(mux.Options{Protocol: "smux", Dialer: &singMuxTestDialer{dial: func(d M.Socksaddr) (net.Conn, error) {
		return dialSingMuxVLESS(port, user, d)
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	target := M.SocksaddrFromNet(echo.addr())
	checkIdleOuterClosed(t, c, func() (net.Conn, error) { return client.DialContext(context.Background(), "tcp", target) })
}
