package kernel

import (
	"context"
	"crypto/rand"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// startHy2ProbeTarget 起一个 hy2 入站，raw 追加到默认配置上，返回服务端地址。
func startHy2ProbeTarget(t *testing.T, extra map[string]any) *net.UDPAddr {
	t.Helper()
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := reservePort(t)
	raw := map[string]any{"cert_path": certPath, "key_path": keyPath, "network": "udp"}
	for k, v := range extra {
		raw[k] = v
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: raw}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// sendProbes 发 count 个 size 字节的包（mutate 改写每个包），返回 wait 内收到的回包数。
func sendProbes(t *testing.T, server *net.UDPAddr, count, size int, mutate func([]byte), wait time.Duration) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for range count {
		packet := make([]byte, size)
		_, _ = rand.Read(packet)
		if mutate != nil {
			mutate(packet)
		}
		if _, err := conn.WriteToUDP(packet, server); err != nil {
			t.Fatal(err)
		}
	}
	replies := 0
	buf := make([]byte, 2048)
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	for {
		if _, _, err := conn.ReadFromUDP(buf); err != nil {
			return replies
		}
		replies++
	}
}

// 开混淆的入站对随机探测包一个字都不回（调研 #4）：随机字节解混淆后约一半像长包头，
// 版本号随机，不关版本协商包时 quic-go 会回 VN，暴露 UDP 端口上有 QUIC 服务；
// 另一半像短包头，也不能回无状态重置。
func TestHysteria2SalamanderSilentToRandomProbes(t *testing.T) {
	server := startHy2ProbeTarget(t, map[string]any{"obfs": map[string]any{"type": "salamander", "password": "probe-obfs"}})
	if got := sendProbes(t, server, 64, 1250, nil, time.Second); got != 0 {
		t.Fatalf("混淆入站对随机探测回了 %d 个包", got)
	}
}

// 没开混淆的入站对未知连接的短包头回无状态重置（调研 #3）：客户端休眠或空闲后拿着
// 失效连接发包，立刻收到 reset 重连，不用等空闲超时。
func TestHysteria2StatelessResetWithoutObfs(t *testing.T) {
	server := startHy2ProbeTarget(t, nil)
	shortHeader := func(p []byte) { p[0] = 0x40 | p[0]&0x3f }
	if got := sendProbes(t, server, 4, 1250, shortHeader, 2*time.Second); got == 0 {
		t.Fatal("未混淆入站对未知连接的短包头没有回无状态重置")
	}
}
