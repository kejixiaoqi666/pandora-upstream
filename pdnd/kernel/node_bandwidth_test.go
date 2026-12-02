package kernel

import (
	"context"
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
		{raw: float64(nodeBandwidthMaxMbps + 1), want: 0},
		{raw: "300", want: 0},
		// 面板下发的文档按 UseNumber 解码（node/server_config.go），线上走的是这一种
		{raw: json.Number("132"), want: 132},
		{raw: json.Number("1.5"), want: 0},
		{raw: json.Number("0"), want: 0},
	} {
		cfg := &core.InboundConfig{Raw: map[string]any{}}
		if tc.raw != nil {
			cfg.Raw["bandwidth_limit_mbps"] = tc.raw
		}
		if got := nodeBandwidthMbps(cfg); got != tc.want {
			t.Errorf("%v：得到 %d，期望 %d", tc.raw, got, tc.want)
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

// 上下行合计受同一个桶约束：80 Mbps（10 MB/s）下，两个方向共 3 MB 去掉桶容量 256 KiB，约需 0.27 秒。
func TestNodeBandwidthLimitsBothDirections(t *testing.T) {
	lim := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": float64(80)}})
	if lim == nil {
		t.Fatal("应建出令牌桶")
	}
	upstream, peer := net.Pipe()
	defer peer.Close()
	conn := limitTCP(upstream, lim)
	defer conn.Close()

	const each = 1536 * 1024
	go func() {
		// 对端：先收上行，再发下行。
		_, _ = io.CopyN(io.Discard, peer, each)
		_, _ = peer.Write(make([]byte, each))
	}()
	start := time.Now()
	if _, err := conn.Write(make([]byte, each)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, each)); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	want := time.Duration(float64(2*each-256*1024) / 10_000_000 * float64(time.Second))
	if elapsed < want*8/10 || elapsed > want*3 {
		t.Fatalf("耗时 %v，期望约 %v", elapsed, want)
	}
}

// UDP 会话收发同样计入总带宽，地址照常带回。
func TestNodeBandwidthPacketConn(t *testing.T) {
	lim := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": float64(1)}})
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

// 统一出口：配了总带宽的入站拨出的上游被套上桶，关掉照常归还连接名额。
func TestNodeBandwidthPlane(t *testing.T) {
	target := newSniffTarget(t, "")
	meta, dest := target.meta()
	meta.UserID = 42
	p := quotaPlane(t, 1)
	p.bw = newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": float64(100)}})
	c1, err := p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c1.(*bandwidthConn); !ok {
		t.Fatalf("上游应套上总带宽，得到 %T", c1)
	}
	_ = c1.Close()
	c2, err := p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatalf("套了总带宽的连接关掉后应归还名额：%v", err)
	}
	_ = c2.Close()
}
