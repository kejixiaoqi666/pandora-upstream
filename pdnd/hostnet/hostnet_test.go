package hostnet

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

// counting 记下 Control 被调了几次；deny 为真时拒绝 socket（宿主 protect 失败的情形）。
type counting struct {
	calls atomic.Int32
	deny  atomic.Bool
}

func (c *counting) control(string, string, syscall.RawConn) error {
	c.calls.Add(1)
	if c.deny.Load() {
		return errors.New("protect 失败")
	}
	return nil
}

func tcpEcho(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return ln
}

// 到节点的 TCP、UDP 与 ICE 用的每个 socket 都经过宿主控制；控制拒绝时 socket 不可用。
func TestEverySocketGoesThroughHostControl(t *testing.T) {
	ctrl := &counting{}
	n := &Network{Control: ctrl.control}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	ln := tcpEcho(t)
	conn, err := n.DialContext(ctx, "tcp", M.ParseSocksaddr(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Fatalf("TCP 回声=%q err=%v", got, err)
	}
	_ = conn.Close()
	if ctrl.calls.Load() != 1 {
		t.Fatalf("TCP 拨号后 Control 调用 %d 次", ctrl.calls.Load())
	}

	pc, err := n.ListenPacket(ctx, M.ParseSocksaddr("127.0.0.1:9"))
	if err != nil {
		t.Fatal(err)
	}
	_ = pc.Close()
	if ctrl.calls.Load() != 2 {
		t.Fatalf("UDP 后 Control 调用 %d 次", ctrl.calls.Load())
	}

	pion, err := n.FrawNetwork()
	if err != nil {
		t.Fatal(err)
	}
	ice, err := pion.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	_ = ice.Close()
	dialed, err := pion.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
	if err != nil {
		t.Fatal(err)
	}
	_ = dialed.Close()
	pc2, err := pion.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = pc2.Close()
	if ctrl.calls.Load() != 5 {
		t.Fatalf("ICE socket 后 Control 调用 %d 次", ctrl.calls.Load())
	}

	ctrl.deny.Store(true)
	if _, err := n.DialContext(ctx, "tcp", M.ParseSocksaddr(ln.Addr().String())); err == nil {
		t.Fatal("宿主拒绝后 TCP 仍拨通")
	}
	if _, err := n.ListenPacket(ctx, M.ParseSocksaddr("127.0.0.1:9")); err == nil {
		t.Fatal("宿主拒绝后 UDP 仍可用")
	}
	if _, err := pion.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}); err == nil {
		t.Fatal("宿主拒绝后 ICE socket 仍可用")
	}
}

// ICE 只看得到宿主放行的网卡；按名字、序号取别的网卡都被拒绝。
func TestICEOnlySeesAllowedInterfaces(t *testing.T) {
	all, err := net.Interfaces()
	if err != nil || len(all) == 0 {
		t.Skip("读不到网卡列表")
	}
	keep := all[0].Name
	n := &Network{Control: (&counting{}).control, Interface: func(name string) bool { return name == keep }}
	pion, err := n.FrawNetwork()
	if err != nil {
		t.Fatal(err)
	}
	ifaces, err := pion.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != keep {
		t.Fatalf("网卡列表=%v err=%v", ifaces, err)
	}
	for _, other := range all[1:] {
		if _, err := pion.InterfaceByName(other.Name); err == nil {
			t.Fatalf("未放行的网卡 %s 仍可取到", other.Name)
		}
		if _, err := pion.InterfaceByIndex(other.Index); err == nil {
			t.Fatalf("未放行的网卡序号 %d 仍可取到", other.Index)
		}
	}
	none := &Network{Control: (&counting{}).control, Interface: func(string) bool { return false }}
	pionNone, _ := none.FrawNetwork()
	if _, err := pionNone.Interfaces(); err == nil {
		t.Fatal("一块网卡都不放行时应报错")
	}
	if _, err := (&Network{}).FrawNetwork(); err == nil {
		t.Fatal("没有宿主控制时不应给出 ICE 网络")
	}
}

// 域名经注入的解析器解析，IPv4 优先。
func TestDomainUsesInjectedResolver(t *testing.T) {
	ln := tcpEcho(t)
	port := ln.Addr().(*net.TCPAddr).Port
	var asked string
	n := &Network{
		Control: (&counting{}).control,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			asked = host
			return []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}, nil
		},
	}
	conn, err := n.DialContext(t.Context(), "tcp", M.ParseSocksaddrHostPort("node.example", uint16(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if asked != "node.example" {
		t.Fatalf("解析器收到 %q", asked)
	}
	if got := conn.RemoteAddr().(*net.TCPAddr).IP; !got.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("应先试 IPv4，实际连到 %v", got)
	}
}
