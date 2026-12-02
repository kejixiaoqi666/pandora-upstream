package kernel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"time"

	quic "github.com/apernet/quic-go"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// udpEcho 是本机回环上的 UDP 回显目标。
func udpEcho(t *testing.T) (route.Meta, M.Socksaddr, *net.UDPAddr) {
	t.Helper()
	allowLoopbackTargets(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(buf[:n], addr)
		}
	}()
	addr := pc.LocalAddr().(*net.UDPAddr)
	ap := addr.AddrPort()
	return route.Meta{IP: ap.Addr(), Port: ap.Port(), Network: "udp", SourceIP: netip.MustParseAddr("203.0.113.9")}, M.SocksaddrFromNetIP(ap), addr
}

// quicInitials 用真 QUIC 客户端拨一个只收不回的口，收下客户端首批包。
func quicInitials(t *testing.T, serverName string) [][]byte {
	t.Helper()
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	go func() {
		_, _ = quic.DialAddr(ctx, ln.LocalAddr().String(), &tls.Config{ServerName: serverName, NextProtos: []string{"h3"}, InsecureSkipVerify: true}, &quic.Config{})
	}()
	var pkts [][]byte
	buf := make([]byte, 2048)
	_ = ln.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for len(pkts) < 2 {
		n, _, err := ln.ReadFrom(buf)
		if err != nil {
			break
		}
		pkts = append(pkts, append([]byte(nil), buf[:n]...))
	}
	if len(pkts) < 2 {
		t.Fatalf("QUIC 首批只收到 %d 个包", len(pkts))
	}
	return pkts
}

func TestSniffPacketConnRoutesQUIC(t *testing.T) {
	meta, dest, addr := udpEcho(t)
	pkts := quicInitials(t, "x.blocked.test")
	for name, matcher := range map[string]map[string]any{
		"SNI":   {"domain_suffix": "blocked.test"},
		"应用层协议": {"app_protocol": "quic"},
	} {
		p := sniffPlane(t, core.Route{Matcher: matcher, OutboundTag: BlockTag})
		pc, err := p.ListenUDP(context.Background(), meta, dest)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := pc.(*sniffPacketConn); !ok {
			t.Fatalf("%s：只有 IP、规则用得上，应先嗅探：%T", name, pc)
		}
		// ClientHello 跨两个包：第一个包先攒着，第二个包认全后命中拦截
		if _, err := pc.WriteTo(pkts[0], addr); err != nil {
			t.Fatalf("%s：首包应先攒下：%v", name, err)
		}
		if _, err := pc.WriteTo(pkts[1], addr); err == nil {
			t.Fatalf("%s：命中 block 应写失败", name)
		}
		if _, _, err := pc.ReadFrom(make([]byte, 64)); err == nil {
			t.Fatalf("%s：被拦的会话读应出错", name)
		}
		_ = pc.Close()
	}
}

func TestSniffPacketConnNonQUICAndUnwrap(t *testing.T) {
	meta, dest, addr := udpEcho(t)
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "blocked.test"}, OutboundTag: BlockTag})
	pc, err := p.ListenUDP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	// 不是 QUIC 的首包（DNS 查询样子）：立即建上游，不等超时
	start := time.Now()
	if _, err := pc.WriteTo([]byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00"), addr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := pc.ReadFrom(buf)
	if err != nil || n != 12 {
		t.Fatalf("回显：n=%d err=%v", n, err)
	}
	if d := time.Since(start); d >= SniffTimeout() {
		t.Fatalf("非 QUIC 不该等满嗅探超时：%v", d)
	}
	real, err := sniffedUpstream(pc)
	if err != nil || real == nil {
		t.Fatalf("定下来后应交出真上游：%v", err)
	}
	if _, isSniff := real.(*sniffPacketConn); isSniff {
		t.Fatal("交出的不该还是嗅探包装")
	}
}

func TestSniffPacketConnDeadlineAndClose(t *testing.T) {
	prev := SniffTimeout()
	SetSniffTimeout(2 * time.Second)
	t.Cleanup(func() { SetSniffTimeout(prev) })
	meta, dest, _ := udpEcho(t)
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})

	// 还没定下来时设读截止时间：读立即超时返回（转发收尾靠它打断下行）
	pc, _ := p.ListenUDP(context.Background(), meta, dest)
	done := make(chan error, 1)
	go func() { _, _, err := pc.ReadFrom(make([]byte, 8)); done <- err }()
	time.Sleep(50 * time.Millisecond)
	_ = pc.SetReadDeadline(time.Now())
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("应是读超时：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("设截止时间没打断等待")
	}
	if _, err := sniffedUpstream(pc); err == nil {
		t.Fatal("截止时间已过，等上游应出错")
	}
	_ = pc.Close()

	// 建上游前关闭：读立即出错
	pc, _ = p.ListenUDP(context.Background(), meta, dest)
	_ = pc.Close()
	if _, _, err := pc.ReadFrom(make([]byte, 8)); err == nil {
		t.Fatal("关闭后读应出错")
	}
}

// hy2 / TUIC 的转发拿到嗅探中的上游：上行先逐包写给它，定下来后上下行都换成真上游，回包照常到达，收尾不卡。
func TestHy2RelayOverSniffedUpstream(t *testing.T) {
	meta, dest, _ := udpEcho(t)
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "blocked.test"}, OutboundTag: BlockTag})
	pc, err := p.ListenUDP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pc.(*sniffPacketConn); !ok {
		t.Fatalf("应先嗅探：%T", pc)
	}
	defer pc.Close()
	conn := newMemTestClientConn()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var up, down atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		relayHy2UDP(ctx, conn, pc, dest, nil, 1, nil, &up, &down)
	}()
	const n = 20
	for i := range n {
		conn.send([]byte{0x12, 0x34, byte(i), 0, 0, 1, 0, 0, 0, 0, 0, 0}, dest)
	}
	deadline := time.Now().Add(3 * time.Second)
	for conn.replies.Load() < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := conn.replies.Load(); got != n {
		t.Fatalf("回包 %d 个，期望 %d", got, n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("转发没有收尾")
	}
}
