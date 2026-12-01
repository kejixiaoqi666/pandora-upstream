package outbound

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

// send_through 的取值口径与面板 normalizeSendThrough、前端 sendThroughProblem 一致：两边各有一张表，改口径三处一起改。
func TestSendThroughParse(t *testing.T) {
	for _, tc := range []struct {
		raw     any
		present bool
		want    string
		bad     bool
	}{
		{present: false},
		{raw: nil, present: true},
		{raw: "  ", present: true},
		{raw: " 192.0.2.10 ", present: true, want: "192.0.2.10"},
		{raw: "::ffff:192.0.2.10", present: true, want: "192.0.2.10"},
		{raw: "2001:db8::1", present: true, want: "2001:db8::1"},
		{raw: "0.0.0.0", present: true, bad: true},
		{raw: "::", present: true, bad: true},
		{raw: "::ffff:0.0.0.0", present: true, bad: true},
		{raw: "224.0.0.1", present: true, bad: true},
		{raw: "ff02::1", present: true, bad: true},
		{raw: "fe80::1%eth0", present: true, bad: true},
		{raw: "192.0.2.10:80", present: true, bad: true},
		{raw: "example.com", present: true, bad: true},
		{raw: 1, present: true, bad: true},
	} {
		settings := map[string]any{}
		if tc.present {
			settings[SendThroughKey] = tc.raw
		}
		got, err := SendThrough(settings)
		if tc.bad {
			if err == nil {
				t.Errorf("%v 应被拒绝，得 %v", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", tc.raw, err)
			continue
		}
		if (tc.want == "" && got.IsValid()) || (tc.want != "" && got.String() != tc.want) {
			t.Errorf("%v → %v，应为 %q", tc.raw, got, tc.want)
		}
	}
	if _, err := New(Options{Tag: "d", Type: "direct", Settings: map[string]any{SendThroughKey: "224.0.0.1"}}); err == nil {
		t.Fatal("direct 出站的 send_through 不合法时应构造失败")
	}
}

// allowPrivate 让直连能连回环（测试的对端都在 127.0.0.1 上），结束后还原。
func allowPrivate(t *testing.T) {
	t.Helper()
	prev := BlockPrivateDestinations()
	SetBlockPrivateDestinations(false)
	t.Cleanup(func() { SetBlockPrivateDestinations(prev) })
}

func boundDirect(t *testing.T, source string) *Direct {
	t.Helper()
	o, err := New(Options{Tag: "d", Type: "direct", Settings: map[string]any{SendThroughKey: source}})
	if err != nil {
		t.Fatal(err)
	}
	return o.(*Direct)
}

// 绑了源 IP 的直连：TCP（用户目标与当上游拨号器两条路）与 UDP 都从这个 IP 发出。
// 对端在 127.0.0.1，源 IP 用同一网段里的 127.0.0.2（Linux 回环整段可绑），没绑时系统会选 127.0.0.1。
func TestDirectSendThroughBindsSource(t *testing.T) {
	allowPrivate(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srcs := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			srcs <- host
			_ = c.Close()
		}
	}()
	dest := M.ParseSocksaddr(ln.Addr().String())
	d := boundDirect(t, "127.0.0.2")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	for name, dial := range map[string]func() (net.Conn, error){
		"DialTCP":     func() (net.Conn, error) { return d.DialTCP(ctx, dest) },
		"DialContext": func() (net.Conn, error) { return d.DialContext(ctx, "tcp", dest) },
	} {
		c, err := dial()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = c.Close()
		if got := <-srcs; got != "127.0.0.2" {
			t.Fatalf("%s 的源地址是 %s，应为 127.0.0.2", name, got)
		}
	}

	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	pc, err := d.ListenUDP(ctx, M.ParseSocksaddr(udp.LocalAddr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.WriteTo([]byte("x"), udp.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 8)
	_, from, err := udp.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := from.(*net.UDPAddr).IP.String(); got != "127.0.0.2" {
		t.Fatalf("UDP 的源地址是 %s，应为 127.0.0.2", got)
	}

	// 对照：没绑源 IP 的直连由系统选源地址，就是 127.0.0.1（证明上面的 127.0.0.2 来自绑定，不是巧合）
	c, err := NewDirect("plain", "", nil).DialTCP(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if got := <-srcs; got != "127.0.0.1" {
		t.Fatalf("没绑源 IP 时源地址是 %s", got)
	}
}

// 绑了源 IP 只按它的地址族拨：IP 目标族不同当场报错、不拨；域名只解析这一族（不按 domain_strategy）。
func TestDirectSendThroughFamily(t *testing.T) {
	allowPrivate(t)
	d := boundDirect(t, "192.0.2.10")
	ctx := context.Background()
	for _, dest := range []string{"[2001:db8::1]:443"} {
		if _, err := d.DialTCP(ctx, M.ParseSocksaddr(dest)); err == nil || !strings.Contains(err.Error(), "地址族") {
			t.Fatalf("TCP 到 %s 应报地址族不同，得 %v", dest, err)
		}
		if _, err := d.ListenUDP(ctx, M.ParseSocksaddr(dest)); err == nil || !strings.Contains(err.Error(), "地址族") {
			t.Fatalf("UDP 到 %s 应报地址族不同，得 %v", dest, err)
		}
	}
	var asked []string
	d.resolver = recordingResolver{stub: stubResolver{"dual.test": {netip.MustParseAddr("2001:db8::2"), netip.MustParseAddr("192.0.2.20")}}, asked: &asked}
	addrs, err := d.ResolveDomain(ctx, "dual.test")
	if err != nil {
		t.Fatal(err)
	}
	if len(addrs) != 1 || addrs[0].String() != "192.0.2.20" || asked[0] != "ip4" {
		t.Fatalf("绑 IPv4 源只该解析 IPv4：问了 %v，得 %v", asked, addrs)
	}
	v6 := boundDirect(t, "2001:db8::10")
	v6.strategy = StrategyIPv4Only // 源 IP 的族压过 domain_strategy：IPv4 的地址从这个源 IP 拨不出去
	asked = nil
	v6.resolver = recordingResolver{stub: stubResolver{"dual.test": {netip.MustParseAddr("2001:db8::2"), netip.MustParseAddr("192.0.2.20")}}, asked: &asked}
	if addrs, err := v6.ResolveDomain(ctx, "dual.test"); err != nil || len(addrs) != 1 || !addrs[0].Is6() || asked[0] != "ip6" {
		t.Fatalf("绑 IPv6 源只该解析 IPv6：问了 %v，得 %v %v", asked, addrs, err)
	}
}

type recordingResolver struct {
	stub  stubResolver
	asked *[]string
}

func (r recordingResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	*r.asked = append(*r.asked, network)
	return r.stub.LookupNetIP(ctx, network, host)
}
