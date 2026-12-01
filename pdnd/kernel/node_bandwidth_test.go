package kernel

import (
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestNodeBandwidthMbps(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want int
	}{
		{raw: nil, want: 0},
		{raw: float64(300), want: 300},
		{raw: 300, want: 300},
		{raw: float64(0), want: 0},
		{raw: float64(-1), want: 0},
		{raw: 1.5, want: 0},
		{raw: float64(nodeBandwidthMaxMbps), want: nodeBandwidthMaxMbps},
		{raw: float64(nodeBandwidthMaxMbps + 1), want: 0},
		{raw: "300", want: 0},
		// gRPC 下发的文档按 UseNumber 解码（node/server_config.go），线上走的是这一种
		{raw: json.Number("132"), want: 132},
		{raw: json.Number("1.5"), want: 0},
		{raw: json.Number("0"), want: 0},
		{raw: json.Number("100001"), want: 0},
	} {
		cfg := &core.InboundConfig{Raw: map[string]any{}}
		if tc.raw != nil {
			cfg.Raw["bandwidth_limit_mbps"] = tc.raw
		}
		if got := nodeBandwidthMbps(cfg); got != tc.want {
			t.Errorf("%#v：得到 %d，期望 %d", tc.raw, got, tc.want)
		}
	}
	if nodeBandwidthMbps(nil) != 0 || newNodeBandwidth(nil) != nil {
		t.Fatal("没有配置应当不限")
	}
}

// 不限时原样返回：没配总带宽的入站连接不多包一层（splice、批量收发都不受影响）。
func TestNodeBandwidthNilPassThrough(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if limitTCP(a, nil) != a {
		t.Fatal("不限时 TCP 应原样返回")
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if limitUDP(pc, nil) != pc {
		t.Fatal("不限时 UDP 应原样返回")
	}
}

// 经真实 NativeCore.ApplyInbound 装的 Trojan 入站：配了总带宽（json.Number，即 gRPC 下发后的形态），
// 上下行合计受同一个桶约束；没配时同样的流量不受限。8 Mbps = 1 MB/s，回显 1 MiB 共 2 MiB，
// 去掉桶容量 256 KiB 约需 1.8 秒。
func TestNodeBandwidthEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	const payload = 1 << 20
	echo := func(t *testing.T, raw map[string]any) time.Duration {
		t.Helper()
		upstream := startLifecycleEcho(t, false)
		p := lifecycleProto{name: "trojan", raw: raw, dial: dialLifecycleTrojan}
		user := core.User{ID: 7001, UUID: "bandwidth-trojan"}
		_, port, _ := startLifecycleCore(t, p, []core.User{user})
		conn, err := p.dial(port, user, upstream.addr())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		start := time.Now()
		go func() { _, _ = conn.Write(make([]byte, payload)) }()
		if _, err := io.ReadFull(conn, make([]byte, payload)); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	if elapsed := echo(t, map[string]any{}); elapsed > time.Second {
		t.Fatalf("没配总带宽时不应受限：回显 %d 字节用了 %v", payload, elapsed)
	}
	elapsed := echo(t, map[string]any{"bandwidth_limit_mbps": json.Number("8")})
	want := time.Duration(float64(2*payload-256*1024) / 1_000_000 * float64(time.Second))
	if elapsed < want*8/10 || elapsed > want*3 {
		t.Fatalf("总带宽没按上下行合计生效：回显用了 %v，期望约 %v", elapsed, want)
	}
}

// UDP 会话收发同样计入总带宽，地址照常带回。
func TestNodeBandwidthPacketConn(t *testing.T) {
	lim := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	raw, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	conn := limitUDP(raw, lim)
	defer conn.Close()
	// 先把桶取空：1 Mbps = 125000 B/s，再发 1000 字节约要 8 ms。
	if err := waitBandwidth(lim, lim.Burst()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := conn.WriteTo(make([]byte, 1000), server.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 5*time.Millisecond {
		t.Fatal("桶空时写应等令牌")
	}
	buf := make([]byte, 2000)
	n, from, err := server.ReadFrom(buf)
	if err != nil || n != 1000 {
		t.Fatalf("服务端收到 %d 字节，err=%v", n, err)
	}
	if _, err := server.WriteTo(buf[:10], from); err != nil {
		t.Fatal(err)
	}
	n, addr, err := conn.ReadFrom(buf)
	if err != nil || n != 10 || addr.String() != server.LocalAddr().String() {
		t.Fatalf("回包 %d 字节 来自 %v，err=%v", n, addr, err)
	}
}
