package kernel

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// mieru 入站按 listen_ip 监听：只在 127.0.0.2 上收连接，127.0.0.1 同端口没人听。
// 改前 mieru 不管配置一律监听全部地址（上游 AddrPortToUnderlayProperties 传的空串）。
func TestNativeMieruListensOnListenIP(t *testing.T) {
	port := reserveTCPPort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "mieru", Tag: "mieru-listen", Listen: "127.0.0.2", Port: port, Raw: map[string]any{"transport": "tcp"}}}
	adapter, err := newMieruAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &vlessTestPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if err := adapter.AddUsers([]core.User{{ID: 1, UUID: "mieru-listen-user"}}); err != nil { // 有用户才开始监听
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.2:%d", port), 3*time.Second)
	if err != nil {
		t.Fatalf("监听 IP 上应能连上: %v", err)
	}
	_ = c.Close()
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second); err == nil {
		_ = c.Close()
		t.Fatal("只监听 127.0.0.2 时 127.0.0.1 不该有人听")
	}
}
