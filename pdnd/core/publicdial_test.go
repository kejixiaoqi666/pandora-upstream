package core

import (
	"context"
	"errors"
	"net"
	"net/netip"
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
