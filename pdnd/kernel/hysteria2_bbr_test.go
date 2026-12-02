package kernel

import (
	"context"
	"crypto/tls"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hy2 "github.com/sagernet/sing-quic/hysteria2"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// ignore_client_bandwidth（强制 BBR）：取值校验，以及开着时声明带宽与不声明带宽的客户端
// 都能连上并往返（服务端一律 BBR、让客户端也走 BBR，这是 fork 的既有语义，这里只守接线）。
func TestHysteria2IgnoreClientBandwidthValidate(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want bool
		err  string
	}{
		{"缺省关", map[string]any{}, false, ""},
		{"显式关", map[string]any{"ignore_client_bandwidth": false}, false, ""},
		{"开", map[string]any{"ignore_client_bandwidth": true}, true, ""},
		{"开着可带为零的带宽", map[string]any{"ignore_client_bandwidth": true, "up_mbps": 0}, true, ""},
		{"不是布尔", map[string]any{"ignore_client_bandwidth": "yes"}, false, "must be a boolean"},
		{"与上行带宽冲突", map[string]any{"ignore_client_bandwidth": true, "up_mbps": 100}, false, "conflicts with up_mbps"},
		{"与下行带宽冲突", map[string]any{"ignore_client_bandwidth": true, "down_mbps": float64(50)}, false, "conflicts with down_mbps"},
	}
	for _, tc := range cases {
		got, err := hysteria2IgnoreClientBandwidth(tc.raw)
		if tc.err == "" {
			if err != nil || got != tc.want {
				t.Fatalf("%s: got=%v err=%v", tc.name, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Fatalf("%s: 应报 %q，实际 %v", tc.name, tc.err, err)
		}
	}
	certPath, keyPath := testXHTTPServerCertFiles(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: 4443, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath, "ignore_client_bandwidth": true, "down_mbps": 100,
	}}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Validate(spec); err == nil || !strings.Contains(err.Error(), "conflicts with down_mbps") {
		t.Fatalf("Validate 应拒绝强制 BBR 与带宽同时给：%v", err)
	}
}

func TestHysteria2IgnoreClientBandwidthClientsConnect(t *testing.T) {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := reserveTCPAndUDPPort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath, "ignore_client_bandwidth": true,
	}}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if err := adapter.AddUsers([]core.User{{ID: 7, UUID: "bbr-secret"}}); err != nil {
		t.Fatal(err)
	}
	direct := outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil)
	for _, tc := range []struct {
		name    string
		rx, tx  uint64
		payload string
	}{
		{"客户端声明带宽（原来会走 Brutal）", 50_000_000, 50_000_000, "declared"},
		{"客户端不声明带宽", 0, 0, "auto"},
	} {
		client, err := hy2.NewClient(hy2.ClientOptions{
			Context: ctx, Dialer: direct, ServerAddress: M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port)),
			Password: "bbr-secret", ReceiveBPS: tc.rx, SendBPS: tc.tx,
			TLSConfig: &hysteria2TLSConfig{std: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		tcp, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if _, err := tcp.Write([]byte(tc.payload)); err != nil {
			t.Fatal(err)
		}
		_ = tcp.SetReadDeadline(time.Now().Add(3 * time.Second))
		got := make([]byte, len(tc.payload))
		if _, err := io.ReadFull(tcp, got); err != nil || string(got) != tc.payload {
			t.Fatalf("%s: echo=%q err=%v", tc.name, got, err)
		}
		_ = tcp.Close()
		_ = client.CloseWithError(nil)
	}
}

// hy2 的 UDP 会话也套用户限速（原来只有 TCP 子流套）：1000 kbps（125KB/s，桶容量一秒的量）的用户
// 灌 400 包×1000 字节，一秒窗口里回来的不可能超过「桶容量 + 一秒令牌」折成的包数（上下行共用
// 一个桶，下行拿到的只会更少）；不限速时几百毫秒 400 包全回来。超出限速的上行在入口就丢
// （UDP 限速本就如此），所以这里不断言全收回。
func TestHysteria2UDPUsesUserSpeedLimit(t *testing.T) {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := reserveTCPAndUDPPort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath,
	}}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	const kbps = 1000
	if err := adapter.AddUsers([]core.User{{ID: 9, UUID: "limited-secret", SpeedLimit: kbps}}); err != nil {
		t.Fatal(err)
	}
	direct := outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil)
	client, err := hy2.NewClient(hy2.ClientOptions{
		Context: ctx, Dialer: direct, ServerAddress: M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port)),
		Password:  "limited-secret",
		TLSConfig: &hysteria2TLSConfig{std: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseWithError(nil) }()
	udp, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()

	const packets, size = 400, 1000
	payload := make([]byte, size)
	destination := M.ParseSocksaddr("127.0.0.1:53")
	var got atomic.Int64
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := udp.ReadFrom(buf); err != nil {
				return
			}
			got.Add(1)
		}
	}()
	start := time.Now()
	for i := 0; i < packets; i++ {
		if _, err := udp.WriteTo(payload, destination); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	const window = time.Second
	time.Sleep(window - time.Since(start))
	n := int(got.Load())
	// 一秒窗口里上下行合计最多拿到「桶容量 + 一秒的令牌」，下行回来的包不可能超过它；
	// 不限速时 400 包几百毫秒就全回来了。放 10% 余量。
	maxPackets := (core.SpeedLimitBurst(kbps) + core.SpeedLimitBytesPerSecond(kbps)) / size * 11 / 10
	if n > maxPackets {
		t.Fatalf("%v 内回来 %d 包，按 %d kbps 至多约 %d：限速没套到 UDP", window, n, kbps, maxPackets)
	}
	if n < 20 {
		t.Fatalf("%v 内只回来 %d 包，链路没通", window, n)
	}
}
