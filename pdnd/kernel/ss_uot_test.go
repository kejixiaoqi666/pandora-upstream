package kernel

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	SS "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"

	"github.com/aegispanel/nodeagent/core"
)

// ssUOTEcho 经 UoT 包连接发 n 个包、逐个读回显，再关连接并等流量结算。
func ssUOTEcho(t *testing.T, pc net.PacketConn, target M.Socksaddr, n, size int) {
	t.Helper()
	payload := make([]byte, size)
	got := make([]byte, 2048)
	_ = pc.SetDeadline(time.Now().Add(5 * time.Second))
	for i := 0; i < n; i++ {
		payload[0] = byte(i)
		if _, err := pc.WriteTo(payload, target); err != nil {
			t.Fatal(err)
		}
		m, _, err := pc.ReadFrom(got)
		if err != nil {
			t.Fatalf("第 %d 个包没回显：%v", i, err)
		}
		if m != size || got[0] != byte(i) {
			t.Fatalf("第 %d 个包回显不对：长度 %d 首字节 %d", i, m, got[0])
		}
	}
	_ = pc.Close()
}

// waitSSTraffic 等用户 uid 的上下行都到 want（UoT 结束收尾是异步的）。
func waitSSTraffic(t *testing.T, snap func() ([]core.UserTraffic, error), uid int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var up, down int64
	for time.Now().Before(deadline) {
		traffic, err := snap()
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range traffic {
			if tr.ID == uid {
				up += tr.Upload
				down += tr.Download
			}
		}
		if up >= want && down >= want {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if up != want || down != want {
		t.Fatalf("UoT 流量 上行 %d 下行 %d，应各为 %d（按 UDP 负载记，帧头不算）", up, down, want)
	}
}

// 经典 Shadowsocks 入站认 sing UoT：v2 与旧版 v1 魔术地址都能把 UDP 包在 TCP 里转出去，流量按 UDP 负载记。
func TestShadowsocksUOT(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version uint8
		magic   string
	}{{"v2", uot.Version, uot.MagicAddress}, {"v1", uot.LegacyVersion, uot.LegacyMagicAddress}} {
		t.Run(tc.name, func(t *testing.T) {
			port := reserveTCPAndUDPPort(t)
			spec := InboundSpec{Config: core.InboundConfig{Protocol: "shadowsocks", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"method": "aes-128-gcm"}}}
			value, err := newShadowsocksAdapter(spec)
			if err != nil {
				t.Fatal(err)
			}
			adapter := value.(*shadowsocksAdapter)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = adapter.Close() })
			const password = "ss-uot-password"
			if err := adapter.AddUsers([]core.User{{ID: 501, UUID: password}}); err != nil {
				t.Fatal(err)
			}
			raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: password})
			if err != nil {
				t.Fatal(err)
			}
			stream := method.DialEarlyConn(raw, M.Socksaddr{Fqdn: tc.magic})
			target := M.ParseSocksaddr("127.0.0.1:53")
			pc, err := (&uot.Client{Version: tc.version}).DialConn(stream, false, target)
			if err != nil {
				t.Fatal(err)
			}
			ssUOTEcho(t, pc, target, 20, 500)
			waitSSTraffic(t, adapter.SnapshotTraffic, 501, 20*500)
		})
	}
}

// Shadowsocks 2022 入站同样认 UoT v2。
func TestSS2022UOT(t *testing.T) {
	const method = "2022-blake3-aes-128-gcm"
	user := core.User{ID: 502, UUID: "6f1c3e2a-0b4d-4c8e-9a7f-1d2e3f4a5b6c"}
	a := startSS2022Adapter(t, method, &hysteriaEchoPlane{}, nil, user)
	stream := ss2022DialClient(t, method, ss2022TestClientPSKs(a, user.UUID), fmt.Sprintf("127.0.0.1:%d", a.spec.Config.Port), M.Socksaddr{Fqdn: uot.MagicAddress}, nil)
	t.Cleanup(func() { _ = stream.Close() })
	target := M.ParseSocksaddr("127.0.0.1:53")
	pc, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, target)
	if err != nil {
		t.Fatal(err)
	}
	ssUOTEcho(t, pc, target, 20, 500)
	waitSSTraffic(t, a.SnapshotTraffic, 502, 20*500)
}

// 端口 0 只在 TCP 请求头里、且目标是 UoT 魔术地址时放行；普通域名与 UDP 包里的目标照旧拒绝。
func TestSSAddrUOTPortZero(t *testing.T) {
	enc := func(host string) []byte {
		b := []byte{3, byte(len(host))}
		b = append(b, host...)
		return append(b, 0, 0)
	}
	for _, tc := range []struct {
		host string
		tcp  bool
		ok   bool
	}{
		{uot.MagicAddress, true, true},
		{uot.LegacyMagicAddress, true, true},
		{"example.com", true, false},
		{uot.MagicAddress, false, false},
	} {
		var d vlessDestination
		var err error
		if tc.tcp {
			_, err = parseSSDestination(enc(tc.host), &d)
		} else {
			_, err = parseSSAddr(enc(tc.host), &d)
		}
		if (err == nil) != tc.ok {
			t.Errorf("%s tcp=%v：err=%v，期望放行=%v", tc.host, tc.tcp, err, tc.ok)
		}
	}
}
