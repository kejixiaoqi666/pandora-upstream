package outbound

import (
	"context"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"testing"

	M "github.com/sagernet/sing/common/metadata"
)

func TestSendThroughParse(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want string
		bad  bool
	}{
		{raw: nil, want: "invalid IP"},
		{raw: "", want: "invalid IP"},
		{raw: "192.0.2.7", want: "192.0.2.7"},
		{raw: " ::ffff:192.0.2.7 ", want: "192.0.2.7"},
		{raw: "2001:db8::7", want: "2001:db8::7"},
		{raw: "0.0.0.0", bad: true},
		{raw: "::", bad: true},
		{raw: "ff02::1", bad: true},
		{raw: "fe80::1%eth0", bad: true},
		{raw: "example.test", bad: true},
		{raw: 7, bad: true},
	} {
		got, err := SendThrough(map[string]any{SendThroughKey: tc.raw})
		if tc.bad {
			if err == nil {
				t.Errorf("%v 应被拒绝", tc.raw)
			}
			continue
		}
		if err != nil || got.String() != tc.want {
			t.Errorf("%v → %v, %v；想要 %s", tc.raw, got, err, tc.want)
		}
	}
	if _, err := newDirect(Options{Tag: "d", Settings: map[string]any{SendThroughKey: "::"}}); err == nil {
		t.Fatal("direct 出站的非法 send_through 应在构造时拒绝")
	}
}

// 绑了源 IP 的直连：TCP 与 UDP 都从这个 IP 出，族不同的目标直接报错。
// 用 127.0.0.2 当第二个本机地址，只有 Linux 的整段回环可直接绑。
func TestBoundDirectUsesSourceIP(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("需要 Linux 回环 127.0.0.0/8 整段可绑")
	}
	source := netip.MustParseAddr("127.0.0.2")
	d := NewBoundDirect("bound", source)

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Addr, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			accepted <- nil
			return
		}
		accepted <- c.RemoteAddr()
		_ = c.Close()
	}()
	conn, err := d.DialContext(context.Background(), "tcp", M.SocksaddrFromNet(ln.Addr()))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if remote, _ := (<-accepted).(*net.TCPAddr); remote == nil || !remote.IP.Equal(net.ParseIP("127.0.0.2")) {
		t.Fatalf("TCP 源地址应为 127.0.0.2，得到 %v", remote)
	}

	pc, err := d.ListenPacket(context.Background(), M.ParseSocksaddr("127.0.0.1:53"))
	if err != nil {
		t.Fatal(err)
	}
	local := pc.LocalAddr().(*net.UDPAddr)
	_ = pc.Close()
	if !local.IP.Equal(net.ParseIP("127.0.0.2")) {
		t.Fatalf("UDP 应绑在 127.0.0.2，得到 %v", local)
	}

	if _, err := d.DialContext(context.Background(), "tcp", M.ParseSocksaddr("[::1]:80")); err == nil || !strings.Contains(err.Error(), "地址族") {
		t.Fatalf("族不同的 TCP 目标应报地址族错误，得到 %v", err)
	}
	if _, err := d.ListenPacket(context.Background(), M.ParseSocksaddr("[::1]:53")); err == nil || !strings.Contains(err.Error(), "地址族") {
		t.Fatalf("族不同的 UDP 目标应报地址族错误，得到 %v", err)
	}
}

// 绑了 IPv4 源地址时域名只解析 A 记录。
func TestBoundDirectResolvesSourceFamilyOnly(t *testing.T) {
	r := &networkRecorder{}
	d := NewBoundDirect("bound", netip.MustParseAddr("192.0.2.7"))
	d.resolver = r
	_, _ = d.resolve(context.Background(), "example.test")
	if r.network != "ip4" {
		t.Fatalf("绑 IPv4 源地址时应只解析 ip4，得到 %q", r.network)
	}
	d6 := NewBoundDirect("bound6", netip.MustParseAddr("2001:db8::7"))
	d6.resolver = r
	_, _ = d6.resolve(context.Background(), "example.test")
	if r.network != "ip6" {
		t.Fatalf("绑 IPv6 源地址时应只解析 ip6，得到 %q", r.network)
	}
}

type networkRecorder struct{ network string }

func (r *networkRecorder) LookupNetIP(_ context.Context, network, _ string) ([]netip.Addr, error) {
	r.network = network
	return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
}
