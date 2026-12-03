package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestIsPublicAddr(t *testing.T) {
	cases := map[string]bool{
		"1.1.1.1": true, "8.8.8.8": true, "2606:4700::1111": true, "::ffff:1.1.1.1": true,
		"127.0.0.1": false, "::1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "fe80::1": false, "fd00:ec2::254": false, "100.100.100.200": false,
		"0.0.0.0": false, "0.1.2.3": false, "::": false, "224.0.0.1": false, "ff02::1": false,
		"255.255.255.255": false, "240.0.0.1": false, "198.18.0.1": false, "192.0.0.170": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false,
		// 地址里嵌着 IPv4、经网关能到内网的 IPv6 段，与面板 safehttp 同一张表
		"64:ff9b::a00:1": false, "64:ff9b::7f00:1": false, "64:ff9b:1::a00:1": false, "2002:a00:1::": false,
		"2001:0:a00:1::": false, "::a00:1": false, "::7f00:1": false, "fec0::1": false,
		"2001:db8::1": true, "2001:1::1": true, "2003::1": true, "64:ff9b:2::1": true,
		// 带 zone 的 IPv6（协议把 ::1%lo 这类字面量解析成带 zone 的地址）：去 zone 再判。netip.Prefix.Contains 对带
		// zone 的地址一律不命中，不去掉的话 6to4、Teredo、NAT64 比不中上面的段，会判成公网
		"::1%lo": false, "::%lo": false, "2002:a00:1::%eth0": false, "2001:0:a00:1::%eth0": false, "64:ff9b::7f00:1%eth0": false,
		"2606:4700::1111%eth0": true,
		// 边界两侧
		"100.63.255.255": true, "100.128.0.0": true, "172.15.255.255": true, "172.32.0.0": true,
	}
	for text, want := range cases {
		if got := IsPublicAddr(netip.MustParseAddr(text)); got != want {
			t.Errorf("IsPublicAddr(%s)=%v，应为 %v", text, got, want)
		}
	}
}

// 用域名拨号时按解析出的地址判断：localhost 解析到回环，照样不建连。
func TestPublicDialControlRejectsAfterResolution(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	d := net.Dialer{ControlContext: PublicDialControl}
	for _, target := range []string{listener.Addr().String(), net.JoinHostPort("localhost", port)} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := d.DialContext(ctx, "tcp", target)
		cancel()
		if err == nil {
			_ = conn.Close()
			t.Fatalf("%s 不应连上", target)
		}
		if !errors.Is(err, ErrNonPublicTarget) {
			t.Fatalf("%s 的错误应是 ErrNonPublicTarget: %v", target, err)
		}
	}
	select {
	case <-accepted:
		t.Fatal("回环监听收到了连接")
	case <-time.After(200 * time.Millisecond):
	}
}

// 本机地址拨不得：网卡上的公网地址（节点自己的公网 IP）与本地路由表里 local 路由接下的前缀（AnyIP），
// 连过去都是本机。别的公网地址照常放行；地址表变了，过了缓存期就按新的判断；查失败时沿用上一份。
func TestPublicDialControlRejectsLocalInterfaceAddrs(t *testing.T) {
	restoreAddrs, restoreRoutes := interfaceAddrs, localRoutes
	t.Cleanup(func() {
		interfaceAddrs, localRoutes = restoreAddrs, restoreRoutes
		localAddrs.mu.Lock()
		localAddrs.at = time.Time{}
		localAddrs.mu.Unlock()
	})
	addrs, fail := []net.Addr{}, false
	interfaceAddrs = func() ([]net.Addr, error) {
		if fail {
			return nil, errors.New("netlink 不可用")
		}
		return addrs, nil
	}
	var routes []netip.Prefix
	routeFail := false
	localRoutes = func() ([]netip.Prefix, error) {
		if routeFail {
			return nil, errors.New("路由表读不到")
		}
		return routes, nil
	}
	expire := func() { localAddrs.mu.Lock(); localAddrs.at = time.Time{}; localAddrs.mu.Unlock() }
	check := func(target string, want error) {
		t.Helper()
		if err := PublicDialControl(context.Background(), "tcp", target, nil); !errors.Is(err, want) {
			t.Fatalf("%s：%v，应为 %v", target, err, want)
		}
	}
	addrs = []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("2001:db8::7"), Mask: net.CIDRMask(64, 128)}}
	expire()
	check("203.0.113.7:443", ErrLocalTarget)
	check("[::ffff:203.0.113.7]:443", ErrLocalTarget)
	check("[2001:db8::7]:443", ErrLocalTarget)
	check("203.0.113.8:443", nil) // 同网段的别的地址不是本机
	check("[2001:db8::8]:443", nil)
	check("127.0.0.1:443", ErrNonPublicTarget)
	addrs = []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.8"), Mask: net.CIDRMask(24, 32)}}
	check("203.0.113.7:443", ErrLocalTarget) // 缓存期内不重查
	expire()
	check("203.0.113.7:443", nil)
	check("203.0.113.8:443", ErrLocalTarget)
	fail = true
	expire()
	check("203.0.113.8:443", ErrLocalTarget) // 查失败沿用上一份
	fail = false
	routes = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("2001:db8:5::/64"),
		netip.MustParsePrefix("192.0.2.9/32")}
	expire()
	check("198.51.100.55:443", ErrLocalTarget) // AnyIP 整段，不在网卡上
	check("[::ffff:198.51.100.55]:443", ErrLocalTarget)
	check("[2001:db8:5::55]:443", ErrLocalTarget)
	check("192.0.2.9:443", ErrLocalTarget) // 主机路由进精确集合
	check("192.0.2.10:443", nil)
	check("198.51.101.1:443", nil)
	check("[2001:db8:6::1]:443", nil)
	check("203.0.113.8:443", ErrLocalTarget)
	routeFail, routes = true, nil
	expire()
	check("[2001:db8:5::55]:443", ErrLocalTarget) // 路由表读不到也整份沿用上一份
	check("203.0.113.8:443", ErrLocalTarget)
}

// 真网卡：把一个 TEST-NET 地址挂到 lo 上，按它拨号不建连。要 root（改本机网卡），CI 不以 root 跑，跳过。
func TestPublicDialControlRejectsAddrOnRealInterface(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("要 root：往 lo 上加地址")
	}
	const addr = "198.51.100.77"
	if out, err := exec.Command("ip", "addr", "add", addr+"/32", "dev", "lo").CombinedOutput(); err != nil {
		t.Skipf("加地址失败：%v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("ip", "addr", "del", addr+"/32", "dev", "lo").Run() })
	localAddrs.mu.Lock()
	localAddrs.at = time.Time{}
	localAddrs.mu.Unlock()
	listener, err := net.Listen("tcp", addr+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 2)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()
	// 对照组：不带检查能连上，证明地址确实在本机、测试看得见建连
	plain, err := net.DialTimeout("tcp", listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("对照组连不上：%v", err)
	}
	_ = plain.Close()
	<-accepted
	d := net.Dialer{ControlContext: PublicDialControl, Timeout: 2 * time.Second}
	if conn, err := d.Dial("tcp", listener.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("本机网卡上的地址连上了")
	} else if !errors.Is(err, ErrLocalTarget) {
		t.Fatalf("错误应是 ErrLocalTarget：%v", err)
	}
	select {
	case <-accepted:
		t.Fatal("监听收到了连接")
	case <-time.After(200 * time.Millisecond):
	}
}

// 连后核对（不用 root）：本端与对端同一个 IP（127.0.0.1 → 127.0.0.1），以及本端是回环、对端是另一个 IP
// （127.0.0.2 → 127.0.0.1），都是连到了本机：拨号报 ErrLocalTarget，连接带 RST 关掉（对端读到 reset，不是 EOF，
// 节点这边不留 TIME_WAIT）。本端不是回环、也不等于对端的放行路径在要 root 的 TestDialPublicRejectsLocalRoutes 里（C）。
func TestDialNotSelfRejectsLoopbackOrSameIP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	got := make(chan error, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, err = conn.Read(make([]byte, 1))
			got <- err
			_ = conn.Close()
		}
	}()
	for _, source := range []net.IP{nil, net.IPv4(127, 0, 0, 2)} {
		d := net.Dialer{Timeout: 2 * time.Second}
		if source != nil {
			d.LocalAddr = &net.TCPAddr{IP: source}
		}
		if conn, err := dialNotSelf(context.Background(), d, "tcp", listener.Addr().String()); err == nil {
			_ = conn.Close()
			t.Fatalf("本端 %v 连上了本机", source)
		} else if !errors.Is(err, ErrLocalTarget) {
			t.Fatalf("本端 %v：错误应是 ErrLocalTarget：%v", source, err)
		}
		if err := <-got; !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("本端 %v：被拒的连接应带 RST 关掉（对端读到 reset）：%v", source, err)
		}
	}
}

// local 路由（AnyIP）接下的地址都不在网卡上，四种配法（审查第四轮实测的 A–D）。要 root，CI 跳过。
// 每种都核对：DialPublic 拒，本机服务收不到建连（预检读路由表就拒了）；不带检查确实连到本机（看本端地址，
// 证明场景成立）；只有连后核对时，A、B、D 拒，C 认不出（IPv6 从别的网卡上的全局地址选源地址）。
func TestDialPublicRejectsLocalRoutes(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("要 root：加 local 路由与 dummy 网卡")
	}
	ip := func(args ...string) error {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("ip %v：%v %s", args, err, out)
		}
		return nil
	}
	const v4Route, v6Route, v6Other = "198.51.100.0/24", "2001:db8:5::/64", "2001:db8:9::1"
	cases := []struct {
		name, target, wantLocal string // wantLocal：不带检查时内核选的本端 IP
		setup                   [][]string
		postCheck               bool // 只有连后核对能不能拒
	}{
		{"A IPv4 local 路由", "198.51.100.55", "198.51.100.55",
			[][]string{{"route", "add", "local", v4Route, "dev", "lo"}}, true},
		{"B IPv4 local 路由带 src 127.0.0.1", "198.51.100.55", "127.0.0.1",
			[][]string{{"route", "add", "local", v4Route, "dev", "lo", "src", "127.0.0.1"}}, true},
		{"C IPv6 local 路由，别的网卡上有全局地址", "2001:db8:5::55", v6Other, [][]string{
			{"link", "add", "pdndt0", "type", "dummy"}, {"link", "set", "pdndt0", "up"},
			{"-6", "addr", "add", v6Other + "/128", "dev", "pdndt0", "nodad"},
			{"-6", "route", "add", "local", v6Route, "dev", "lo"}}, false},
		{"D IPv6 local 路由，别的网卡上没有全局地址", "2001:db8:5::55", "::1",
			[][]string{{"-6", "route", "add", "local", v6Route, "dev", "lo"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				_ = ip("route", "del", "local", v4Route, "dev", "lo")
				_ = ip("-6", "route", "del", "local", v6Route, "dev", "lo")
				_ = ip("link", "del", "pdndt0")
				localAddrs.mu.Lock()
				localAddrs.at = time.Time{}
				localAddrs.mu.Unlock()
			})
			for _, args := range tc.setup {
				if err := ip(args...); err != nil {
					t.Skip(err)
				}
			}
			localAddrs.mu.Lock()
			localAddrs.at = time.Time{}
			localAddrs.mu.Unlock()
			listener, err := net.Listen("tcp", "[::]:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			var accepted atomic.Int32
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					accepted.Add(1)
					_ = conn.Close()
				}
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			target := net.JoinHostPort(tc.target, port)
			// 先拨 DialPublic：这时还没有别的建连，本机服务收到的都是它带来的
			if conn, err := DialPublic(context.Background(), net.Dialer{Timeout: 2 * time.Second}, "tcp", target); err == nil {
				_ = conn.Close()
				t.Error("DialPublic 连上了本机")
			} else if !errors.Is(err, ErrLocalTarget) {
				t.Errorf("DialPublic 的错误应是 ErrLocalTarget：%v", err)
			}
			time.Sleep(200 * time.Millisecond)
			if n := accepted.Load(); n != 0 {
				t.Errorf("预检就该拒，本机服务却收到了 %d 次建连", n)
			}
			if err := PublicDialControl(context.Background(), "tcp", target, nil); !errors.Is(err, ErrLocalTarget) {
				t.Errorf("预检应按本地路由拒：%v", err)
			}
			plain, err := net.DialTimeout("tcp", target, 2*time.Second)
			if err != nil {
				t.Fatalf("不带检查连不上，场景不成立：%v", err)
			}
			local := addrIP(plain.LocalAddr())
			_ = plain.Close()
			if local.String() != tc.wantLocal {
				t.Fatalf("本端是 %v 不是 %s，本机网络和这个场景对不上", local, tc.wantLocal)
			}
			conn, err := dialNotSelf(context.Background(), net.Dialer{Timeout: 2 * time.Second}, "tcp", target)
			switch {
			case tc.postCheck && !errors.Is(err, ErrLocalTarget):
				t.Errorf("只有连后核对时应拒（本端 %v）：%v", local, err)
			case !tc.postCheck && err != nil:
				t.Errorf("对照：连后核对认不出 IPv6 从别的网卡选的源地址，应连上：%v", err)
			}
			if conn != nil {
				_ = conn.Close()
			}
		})
	}
}

// 换掉本机地址的两个来源并清空缓存，测试结束换回。
func stubLocalAddrs(t *testing.T, addrs func() ([]net.Addr, error), routes func() ([]netip.Prefix, error)) {
	t.Helper()
	restoreAddrs, restoreRoutes := interfaceAddrs, localRoutes
	reset := func() {
		localAddrs.mu.Lock()
		localAddrs.snap, localAddrs.at, localAddrs.warnedAt = nil, time.Time{}, time.Time{}
		localAddrs.mu.Unlock()
	}
	t.Cleanup(func() { interfaceAddrs, localRoutes = restoreAddrs, restoreRoutes; reset() })
	interfaceAddrs, localRoutes = addrs, routes
	reset()
}

// 第一次加载时路由表就读不到：先存网卡地址那份（节点自己的公网 IP 照样拒），限频记一条 warn；
// 失败不算刷新过，下一次拨号再查，路由表恢复后 AnyIP 整段也拒。
func TestLocalAddrsFirstLoadKeepsInterfaceAddrsAndWarns(t *testing.T) {
	routeFail := true
	stubLocalAddrs(t, func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)}}, nil
	}, func() ([]netip.Prefix, error) {
		if routeFail {
			return nil, errors.New("路由表读不到")
		}
		return []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, nil
	})
	var logs bytes.Buffer
	restoreLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(restoreLog) })
	check := func(target string, want error) {
		t.Helper()
		if err := PublicDialControl(context.Background(), "tcp", target, nil); !errors.Is(err, want) {
			t.Fatalf("%s：%v，应为 %v", target, err, want)
		}
	}
	check("203.0.113.7:443", ErrLocalTarget)
	check("198.51.100.55:443", nil) // 路由表读不到，AnyIP 整段认不出
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("两次失败应限频成 1 条 warn，实际 %d 条：%s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "只有网卡地址") {
		t.Fatalf("warn 应写明暂用网卡地址：%s", logs.String())
	}
	routeFail = false
	check("198.51.100.55:443", ErrLocalTarget)
	check("203.0.113.7:443", ErrLocalTarget)
}

// 刷新在锁外：已有一份本机地址时，过期后正在加载的那次卡住，别的拨号照样用旧的一份立刻判完，不在锁上等。
func TestLocalAddrsRefreshDoesNotBlockDialers(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	block := false
	stubLocalAddrs(t, func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)}}, nil
	}, func() ([]netip.Prefix, error) {
		if block {
			close(entered)
			<-release
		}
		return nil, nil
	})
	if err := PublicDialControl(context.Background(), "tcp", "203.0.113.7:443", nil); !errors.Is(err, ErrLocalTarget) {
		t.Fatalf("第一份没加载上：%v", err)
	}
	block = true
	localAddrs.mu.Lock()
	localAddrs.at = time.Time{}
	localAddrs.mu.Unlock()
	refreshed := make(chan struct{})
	go func() {
		_ = PublicDialControl(context.Background(), "tcp", "192.0.2.1:443", nil)
		close(refreshed)
	}()
	<-entered
	got := make(chan error, 1)
	go func() { got <- PublicDialControl(context.Background(), "tcp", "203.0.113.7:443", nil) }()
	select {
	case err := <-got:
		if !errors.Is(err, ErrLocalTarget) {
			t.Fatalf("刷新期间应按旧的一份判：%v", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("刷新期间别的拨号卡在锁上")
	}
	close(release)
	<-refreshed
}
