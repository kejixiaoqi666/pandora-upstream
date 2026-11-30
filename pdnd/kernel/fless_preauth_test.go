package kernel

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// 认证前的静默连接：同一来源占满 16 个名额后再来一条，服务端关掉这个来源最老的一条；
// 别的来源的连接不受影响。原来是整个入口 256 条连接拒新的，一个来源就能把别人挡在外面。
func TestFlessPreauthSlotsEvictOldestPerSource(t *testing.T) {
	raw, _, _ := anyTLSRealityRaw(t, "127.0.0.1:9")
	raw["wire_version"], raw["carrier"] = 1, "direct"
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	value, err := newFlessAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := value.(*flessAdapter)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := adapter.startListeners(ctx, spec, AdapterHooks{DataPlane: flessRejectPlane{t}}, []flessListener{{listener: listener, carrier: "direct"}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	held := func() int {
		adapter.preauth.mu.Lock()
		defer adapter.preauth.mu.Unlock()
		return adapter.preauth.all.Len()
	}
	dial := func(source string) net.Conn {
		t.Helper()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(source)}, Timeout: time.Second}
		conn, err := d.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	waitHeld := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); held() != want; {
			if time.Now().After(deadline) {
				t.Fatalf("认证前名额 %d，等不到 %d", held(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	closedByServer := func(conn net.Conn) bool {
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		_, err := conn.Read(make([]byte, 1))
		ne, timeout := err.(net.Error)
		return err != nil && !(timeout && ne.Timeout())
	}
	other := dial("127.0.0.3")
	var flood []net.Conn
	for range flessPreauthPerSource {
		flood = append(flood, dial("127.0.0.2"))
		waitHeld(len(flood) + 1)
	}
	flood = append(flood, dial("127.0.0.2"))
	if !closedByServer(flood[0]) {
		t.Fatal("同源超出名额时最老的一条没被关")
	}
	waitHeld(flessPreauthPerSource + 1)
	_ = other.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := other.Read(make([]byte, 1)); err == nil {
		t.Fatal("别的来源读到了数据")
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("别的来源的连接被关: %v", err)
	}
}
