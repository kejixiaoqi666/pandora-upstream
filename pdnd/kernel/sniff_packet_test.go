package kernel

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"os"
	"reflect"
	"testing"
	"time"

	quic "github.com/apernet/quic-go"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// sniffQUICInitials 用真 QUIC 客户端向一个只收不回的 UDP 口拨号，收下客户端的首批包
// （Go 缺省带后量子密钥交换，ClientHello 要两个 Initial）。
func sniffQUICInitials(t *testing.T, serverName string) [][]byte {
	t.Helper()
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	dialed := make(chan struct{})
	go func() {
		defer close(dialed)
		_, _ = quic.DialAddr(ctx, ln.LocalAddr().String(), &tls.Config{ServerName: serverName, NextProtos: []string{"h3"}, InsecureSkipVerify: true}, nil)
	}()
	defer func() { cancel(); <-dialed }()
	var pkts [][]byte
	buf := make([]byte, 2048)
	_ = ln.SetReadDeadline(time.Now().Add(2 * time.Second))
	for len(pkts) < 4 {
		n, _, err := ln.ReadFrom(buf)
		if err != nil {
			break
		}
		pkts = append(pkts, append([]byte(nil), buf[:n]...))
		_ = ln.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	}
	if len(pkts) < 2 {
		t.Fatalf("要两个以上的 Initial 才测得到跨包，只收到 %d 个", len(pkts))
	}
	return pkts
}

// sniffUDPTarget 是包要发去的「目标」与建上游的替身：listen 记下 meta，给一个真 UDP socket。
type sniffUDPTarget struct {
	target net.PacketConn
	metas  chan route.Meta
}

func newSniffUDPTarget(t *testing.T) *sniffUDPTarget {
	t.Helper()
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
	return &sniffUDPTarget{target: target, metas: make(chan route.Meta, 4)}
}

func (s *sniffUDPTarget) listenFn(ctx context.Context, meta route.Meta) (net.PacketConn, error) {
	s.metas <- meta
	return net.ListenPacket("udp", "127.0.0.1:0")
}

func (s *sniffUDPTarget) meta(t *testing.T, within time.Duration) route.Meta {
	t.Helper()
	select {
	case m := <-s.metas:
		return m
	case <-time.After(within):
		t.Fatalf("%v 内没有建上游", within)
		return route.Meta{}
	}
}

func (s *sniffUDPTarget) recv(t *testing.T) ([]byte, net.Addr) {
	t.Helper()
	_ = s.target.SetReadDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 2048)
	n, from, err := s.target.ReadFrom(b)
	if err != nil {
		t.Fatalf("目标没收到包：%v", err)
	}
	return b[:n], from
}

func sniffUDPMeta() route.Meta {
	return route.Meta{IP: sniffTestDest.Addr, Port: 443, Network: "udp", Protocol: "hysteria2", UserID: 7}
}

func TestSniffPacketConnQUIC(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "Video.Example.com")
	dst := newSniffUDPTarget(t)
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), dst.listenFn)
	defer c.Close()

	if _, err := c.WriteTo(pkts[0], dst.target.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-dst.metas:
		t.Fatalf("ClientHello 没收全就建了上游：%+v", m)
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := c.WriteTo(pkts[1], dst.target.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	m := dst.meta(t, time.Second)
	want := sniffUDPMeta()
	want.AppProtocol, want.Domain = "quic", "video.example.com"
	if !reflect.DeepEqual(m, want) { // Meta 带函数字段（ResolveIP），不能直接比
		t.Fatalf("meta：%+v，要 %+v", m, want)
	}
	// 攒的包按顺序原样发到目标，之后的包与回包照常走上游。
	var from net.Addr
	for i := range 2 {
		got, addr := dst.recv(t)
		if !bytes.Equal(got, pkts[i]) {
			t.Fatalf("第 %d 个包不对", i+1)
		}
		from = addr
	}
	if _, err := dst.target.WriteTo([]byte("reply"), from); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 64)
	n, addr, err := c.ReadFrom(b)
	if err != nil || string(b[:n]) != "reply" || addr.String() != dst.target.LocalAddr().String() {
		t.Fatalf("读回 %q from %v err=%v", b[:n], addr, err)
	}
	if _, err := c.WriteTo([]byte("after"), dst.target.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if got, _ := dst.recv(t); string(got) != "after" {
		t.Fatalf("目标收到 %q", got)
	}
}

// 第一个包就不是 QUIC（DNS、游戏）：立即建上游，不等超时。
func TestSniffPacketConnNonQUICFirstPacket(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	dst := newSniffUDPTarget(t)
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), dst.listenFn)
	defer c.Close()
	dns := []byte{0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	if _, err := c.WriteTo(dns, dst.target.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if m := dst.meta(t, 100*time.Millisecond); !reflect.DeepEqual(m, sniffUDPMeta()) {
		t.Fatalf("meta 不该变：%+v", m)
	}
	if got, _ := dst.recv(t); !bytes.Equal(got, dns) {
		t.Fatal("包不对")
	}
}

// 只来了首个 Initial：等满超时按「是 QUIC、没拿到域名」建上游。
func TestSniffPacketConnTimeout(t *testing.T) {
	withSniffTimeout(t, 60*time.Millisecond)
	pkts := sniffQUICInitials(t, "a.example.com")
	dst := newSniffUDPTarget(t)
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), dst.listenFn)
	defer c.Close()
	start := time.Now()
	_, _ = c.WriteTo(pkts[0], dst.target.LocalAddr())
	m := dst.meta(t, 2*time.Second)
	if time.Since(start) < 60*time.Millisecond || m.AppProtocol != "quic" || m.Domain != "" {
		t.Fatalf("等了 %v，meta：%+v", time.Since(start), m)
	}
	if got, _ := dst.recv(t); !bytes.Equal(got, pkts[0]) {
		t.Fatal("包不对")
	}
}

// 一直拼不出 ClientHello（同一个首包反复到）：攒到上限就建上游，不等超时，攒的包都发出去。
func TestSniffPacketConnPacketCap(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "a.example.com")
	dst := newSniffUDPTarget(t)
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), dst.listenFn)
	defer c.Close()
	for range sniffMaxPackets {
		if _, err := c.WriteTo(pkts[0], dst.target.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	if m := dst.meta(t, 100*time.Millisecond); m.AppProtocol != "quic" {
		t.Fatalf("meta：%+v", m)
	}
	for range sniffMaxPackets {
		dst.recv(t)
	}
}

func TestSniffPacketConnListenFailureAndClose(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	boom := errors.New("建上游失败")
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(context.Context, route.Meta) (net.PacketConn, error) { return nil, boom })
	// WriteTo 不等建上游（见 TestSniffPacketConnWriteToNeverBlocksOnListen）：失败由之后的读写报出来
	if _, err := c.WriteTo([]byte{1}, &net.UDPAddr{}); err != nil {
		t.Fatalf("WriteTo：%v", err)
	}
	if _, _, err := c.ReadFrom(make([]byte, 1)); !errors.Is(err, boom) {
		t.Fatalf("ReadFrom：%v", err)
	}
	if _, err := c.WriteTo([]byte{1}, &net.UDPAddr{}); !errors.Is(err, boom) {
		t.Fatalf("定下来之后的 WriteTo：%v", err)
	}
	_ = c.Close()

	// 还在攒包时：读截止时间与 Close 都立即打断等着的读。
	pkts := sniffQUICInitials(t, "a.example.com")
	dst := newSniffUDPTarget(t)
	c = newSniffPacketConn(context.Background(), sniffUDPMeta(), dst.listenFn)
	_, _ = c.WriteTo(pkts[0], dst.target.LocalAddr())
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	if _, _, err := c.ReadFrom(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("ReadFrom：%v", err)
	}
	_ = c.SetReadDeadline(time.Time{})
	got := make(chan error, 1)
	go func() { _, _, err := c.ReadFrom(make([]byte, 1)); got <- err }()
	time.Sleep(10 * time.Millisecond)
	_ = c.Close()
	select {
	case err := <-got:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("ReadFrom：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close 没有打断等着的读")
	}
	select {
	case m := <-dst.metas:
		t.Fatalf("关了还建上游：%+v", m)
	case <-time.After(50 * time.Millisecond):
	}
}

// 建上游慢（如中转握手卡住）：WriteTo 不能跟着等。SS 的读循环是整个入站共用的，一个会话卡在建上游，
// 别的会话照常收发（#117 审查阻塞 2）。建好之后，等待期间排队的包按顺序发出去。
func TestSniffPacketConnWriteToNeverBlocksOnListen(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	dst := newSniffUDPTarget(t)
	release := make(chan struct{})
	slow := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(ctx context.Context, meta route.Meta) (net.PacketConn, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dst.listenFn(ctx, meta)
	})
	defer slow.Close()
	fast, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer fast.Close()
	hub := &ssUDPHub{}
	a := &ssUDPSession{hub: hub, upstream: slow}
	b := &ssUDPSession{hub: hub, upstream: fast}
	to := M.SocksaddrFromNet(dst.target.LocalAddr())
	dest := vlessDestination{IP: to.Addr, Port: to.Port}

	// 同一个读循环里依次处理两个会话的包：第一个不是 QUIC，立即下结论去建上游（卡住）
	start := time.Now()
	for i := range 3 {
		if _, err := a.writeUplink(dest, []byte{0x00, byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.writeUplink(dest, []byte("b")); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("建上游卡住时读循环被挂了 %v", d)
	}
	if got, _ := dst.recv(t); string(got) != "b" {
		t.Fatalf("别的会话的包没照常发出：%q", got)
	}
	close(release)
	for i := range 3 {
		if got, _ := dst.recv(t); !bytes.Equal(got, []byte{0x00, byte(i)}) {
			t.Fatalf("排队的第 %d 个包：%v", i, got)
		}
	}
}

// resolvingUDPConn 是直连出站租约的替身：交出一个解析器（resolveUDPAddr 按它解析域名目标），包照常发到真 socket。
type resolvingUDPConn struct {
	net.PacketConn
	resolve func(host string) ([]netip.Addr, error)
}

func (c resolvingUDPConn) DomainResolver() outbound.DomainResolver { return c }

func (c resolvingUDPConn) ResolveDomain(_ context.Context, host string) ([]netip.Addr, error) {
	return c.resolve(host)
}

// udpTargetReceived 数 target 在 wait 内收到的包数与字节数（每收到一个就重新等 wait）。
func udpTargetReceived(target net.PacketConn, wait time.Duration) (pkts, size int) {
	b := make([]byte, 65536)
	for {
		_ = target.SetReadDeadline(time.Now().Add(wait))
		n, _, err := target.ReadFrom(b)
		if err != nil {
			return pkts, size
		}
		pkts, size = pkts+1, size+n
	}
}

// 调用方按 WriteTo 的返回值计上行流量（SS、hy2 / TUIC 等）。攒着、排队、交给解析的包还没发出去，之后可能被丢
// （队列满、建上游失败、解析失败），计费只能少不能多：返回值之和不超过上游真收到的字节（Opus 审查：改前建上游期间
// 写 100 个 1000 字节计 100000、上游收到 16 个；建不起来时计 100000、收到 0 个）。排队有包数与字节两道上限。
func TestSniffPacketConnBillsOnlyWrittenBytes(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	for _, tc := range []struct {
		name       string
		size, want int // 每包字节；建上游期间写 100 个，建好后上游应收到 want 个
	}{
		{"包数上限", 1000, sniffQueueMax},
		{"字节上限", 8000, sniffQueueBytes / 8000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := newSniffUDPTarget(t)
			release := make(chan struct{})
			c := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(ctx context.Context, meta route.Meta) (net.PacketConn, error) {
				<-release
				return dst.listenFn(ctx, meta)
			})
			defer c.Close()
			billed := 0
			for range 100 {
				n, err := c.WriteTo(bytes.Repeat([]byte{0}, tc.size), dst.target.LocalAddr())
				if err != nil {
					t.Fatal(err)
				}
				billed += n
			}
			close(release)
			pkts, size := udpTargetReceived(dst.target, 500*time.Millisecond)
			if pkts != tc.want || billed > size {
				t.Fatalf("上游收到 %d 个包、%d 字节（期望 %d 个），计费 %d 字节", pkts, size, tc.want, billed)
			}
			// 定下来之后照常按真写出的计
			if n, err := c.WriteTo([]byte("after"), dst.target.LocalAddr()); n != 5 || err != nil {
				t.Fatalf("定下来之后 WriteTo = %d, %v", n, err)
			}
			if got, _ := dst.recv(t); string(got) != "after" {
				t.Fatalf("定下来之后的包：%q", got)
			}
		})
	}
	t.Run("建上游失败", func(t *testing.T) {
		c := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(context.Context, route.Meta) (net.PacketConn, error) {
			return nil, errors.New("建上游失败")
		})
		defer c.Close()
		for range 100 {
			if n, _ := c.WriteTo(bytes.Repeat([]byte{0}, 1000), &net.UDPAddr{}); n != 0 {
				t.Fatalf("没发出去的包计了 %d 字节", n)
			}
		}
	})
	t.Run("解析失败", func(t *testing.T) {
		raw, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		up := resolvingUDPConn{PacketConn: raw, resolve: func(string) ([]netip.Addr, error) { return nil, errors.New("NXDOMAIN") }}
		c := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(context.Context, route.Meta) (net.PacketConn, error) { return up, nil })
		defer c.Close()
		dead := M.Socksaddr{Fqdn: "nxdomain.example.test", Port: 9}
		for range 3 {
			if n, _ := c.WriteTo([]byte("x"), dead); n != 0 {
				t.Fatalf("解析失败的包计了 %d 字节", n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// 定下来以后调用方还会把原样的域名目标交进来（SS 在没定下来时缓存的 lastAddr 有 30 秒）：包装要在真上游上按出站解析
// 后发出去，不能丢（缓存没命中时另起 goroutine 解析）。定下来后 resolveUDPAddr 直接按真上游解析，返回能发的地址。
func TestSniffPacketConnResolvesDomainAfterSettled(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	dst := newSniffUDPTarget(t)
	port := dst.target.LocalAddr().(*net.UDPAddr).Port
	raw, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	up := resolvingUDPConn{PacketConn: raw, resolve: func(string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}}
	c := newSniffPacketConn(context.Background(), sniffUDPMeta(), func(context.Context, route.Meta) (net.PacketConn, error) { return up, nil })
	defer c.Close()
	_, _ = c.WriteTo([]byte("first"), dst.target.LocalAddr())
	if got, _ := dst.recv(t); string(got) != "first" {
		t.Fatalf("首包：%q", got)
	}
	domain := M.Socksaddr{Fqdn: "cached.example.test", Port: uint16(port)}
	_, _ = c.WriteTo([]byte("by-domain"), domain)
	if got, _ := dst.recv(t); string(got) != "by-domain" {
		t.Fatalf("定下来后按域名发的包：%q", got)
	}
	addr, err := resolveUDPAddr(context.Background(), c, domain)
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := addr.(*net.UDPAddr); !ok || u.Port != port || !u.IP.IsLoopback() {
		t.Fatalf("定下来后 resolveUDPAddr 应按真上游解析成地址，得到 %T %v", addr, addr)
	}
}
