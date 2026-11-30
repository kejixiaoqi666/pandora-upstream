package core

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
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

// 本机网卡上的公网地址（节点自己的公网 IP）拨不得：连过去就是本机。别的公网地址照常放行；
// 网卡地址表变了，过了缓存期就按新的判断；查地址表失败时沿用上一份。
func TestPublicDialControlRejectsLocalInterfaceAddrs(t *testing.T) {
	restore := interfaceAddrs
	t.Cleanup(func() {
		interfaceAddrs = restore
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

// 连后核对（不用 root）：回环上本端与对端同一个 IP 就是连到了本机，拨号报 ErrLocalTarget、连接被关；
// 对照组本端绑 127.0.0.2、对端 127.0.0.1，两个 IP 不同，照常连上，证明核对的是「同一个 IP」而不是「回环」。
func TestDialNotSelfRejectsSameLocalAndRemoteIP(t *testing.T) {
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
	ctx := context.Background()
	if conn, err := dialNotSelf(ctx, net.Dialer{Timeout: 2 * time.Second}, "tcp", listener.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("本端与对端同一个 IP 却连上了")
	} else if !errors.Is(err, ErrLocalTarget) {
		t.Fatalf("错误应是 ErrLocalTarget：%v", err)
	}
	if err := <-got; !errors.Is(err, io.EOF) {
		t.Fatalf("被拒的连接应当场关掉（对端读到 EOF）：%v", err)
	}
	other := net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}}
	conn, err := dialNotSelf(ctx, other, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("对照组（127.0.0.2 → 127.0.0.1）应连上：%v", err)
	}
	_, _ = conn.Write([]byte{1})
	_ = conn.Close()
	if err := <-got; err != nil {
		t.Fatalf("对照组的连接应收到数据：%v", err)
	}
}

// local 路由（AnyIP）接下的地址不在网卡地址表里，预检放行（对照组），DialPublic 连后核对拦下。要 root。
func TestDialPublicRejectsLocalRoute(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("要 root：加 local 路由")
	}
	const addr = "198.51.100.78"
	if out, err := exec.Command("ip", "route", "add", "local", addr+"/32", "dev", "lo").CombinedOutput(); err != nil {
		t.Skipf("加 local 路由失败：%v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("ip", "route", "del", "local", addr+"/32", "dev", "lo").Run() })
	localAddrs.mu.Lock()
	localAddrs.at = time.Time{}
	localAddrs.mu.Unlock()
	listener, err := net.Listen("tcp", addr+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	// 对照组：只有预检时连得上，证明这个地址不在网卡地址表里、预检挡不住
	pre := net.Dialer{ControlContext: PublicDialControl, Timeout: 2 * time.Second}
	plain, err := pre.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("对照组（只有预检）应连上：%v", err)
	}
	_ = plain.Close()
	if conn, err := DialPublic(context.Background(), net.Dialer{Timeout: 2 * time.Second}, "tcp", listener.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("local 路由接下的地址连上了")
	} else if !errors.Is(err, ErrLocalTarget) {
		t.Fatalf("错误应是 ErrLocalTarget：%v", err)
	}
}
