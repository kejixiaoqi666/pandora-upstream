package kernel

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	M "github.com/sagernet/sing/common/metadata"
)

// 回声上游：限速端到端测试共用。
func startEchoUpstream(t *testing.T) *net.TCPAddr {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr)
}

// 起一个 Trojan 入站，经 NativeCore.shareLimiters 接上共用桶与节点上限（与 applyInbound 同一入口）。
func startSharedTrojan(t *testing.T, c *NativeCore, upstream *net.TCPAddr, tag string, raw map[string]any, user core.User) int {
	t.Helper()
	port, _ := startSharedTrojanAdapter(t, c, upstream, nil, tag, raw, user)
	return port
}

// plane 为 nil 时用会记录拨号的 vlessTestPlane；长跑测试传不记录的，免得夹具自己涨堆。
func startSharedTrojanAdapter(t *testing.T, c *NativeCore, upstream *net.TCPAddr, plane DataPlane, tag string, raw map[string]any, user core.User) (int, *trojanAdapter) {
	t.Helper()
	port := reserveTCPPort(t)
	adapter := &trojanAdapter{users: make(map[string]trojanUser), active: make(map[net.Conn]struct{})}
	cfg := core.InboundConfig{Tag: tag, Protocol: "trojan", Listen: "127.0.0.1", Port: port, Raw: raw}
	spec := InboundSpec{Config: cfg}
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	c.shareLimiters(adapter, &cfg)
	if plane == nil {
		plane = &vlessTestPlane{target: M.SocksaddrFromNet(upstream).Unwrap()}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{
		DataPlane: plane,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	if err := adapter.AddUsers([]core.User{user}); err != nil {
		t.Fatal(err)
	}
	return port, adapter
}

func dialTrojan(t *testing.T, port int, secret string, upstream *net.TCPAddr) net.Conn {
	t.Helper()
	client, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	_ = client.SetDeadline(time.Now().Add(60 * time.Second))
	header := []byte(trojanPasswordProof(secret) + "\r\n")
	header = append(header, 1, 1)
	header = append(header, upstream.IP.To4()...)
	header = append(header, byte(upstream.Port>>8), byte(upstream.Port), '\r', '\n')
	if _, err := client.Write(header); err != nil {
		t.Fatal(err)
	}
	return client
}

// 耗掉桶里的初始令牌，之后量到的才是稳态速率。
func drainBucket(t *testing.T, client net.Conn, kbps int) {
	t.Helper()
	drain := make([]byte, core.SpeedLimitBurst(kbps))
	go func() { _, _ = client.Write(drain) }()
	if _, err := io.ReadFull(client, make([]byte, len(drain))); err != nil {
		t.Fatal(err)
	}
}

// 节点上限真的限住连接：用户自己不限速（0）、或用户值远高于节点上限，都按节点上限走。
func TestNodeCapEnforcedEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	const capKbps = 128 // 16000 字节/秒
	for name, userKbps := range map[string]int{"用户不限速": 0, "用户值高于节点上限": 100000} {
		t.Run(name, func(t *testing.T) {
			upstream := startEchoUpstream(t)
			c := &NativeCore{}
			// 数字用 gRPC 下发后的形态：节点端按 UseNumber 解码，是 json.Number（node/server_config.go）
			port := startSharedTrojan(t, c, upstream, core.TagScopePrefix("p")+"in", map[string]any{"speed_limit_kbps": json.Number(strconv.Itoa(capKbps))},
				core.User{ID: 9, UUID: "cap-secret", SpeedLimit: userKbps})
			client := dialTrojan(t, port, "cap-secret", upstream)
			drainBucket(t, client, capKbps)
			const sample = 16000
			start := time.Now()
			go func() { _, _ = client.Write(make([]byte, sample)) }()
			if _, err := io.ReadFull(client, make([]byte, sample)); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed < time.Second {
				t.Fatalf("节点上限没生效：%d 字节往返只用了 %v", sample, elapsed)
			}
		})
	}
}

// 同一面板的两个入站、同一用户：两条连接共用一个桶，总速率不翻倍。
func TestSharedBucketAcrossInboundsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	const kbps = 128
	upstream := startEchoUpstream(t)
	c := &NativeCore{}
	user := core.User{ID: 3, UUID: "shared-secret", SpeedLimit: kbps}
	scope := core.TagScopePrefix("panel-x")
	p1 := startSharedTrojan(t, c, upstream, scope+"in1", nil, user)
	p2 := startSharedTrojan(t, c, upstream, scope+"in2", nil, user)
	c1 := dialTrojan(t, p1, "shared-secret", upstream)
	c2 := dialTrojan(t, p2, "shared-secret", upstream)
	drainBucket(t, c1, kbps)

	const sample = 16000
	var wg sync.WaitGroup
	start := time.Now()
	for _, cl := range []net.Conn{c1, c2} {
		wg.Add(1)
		go func(cl net.Conn) {
			defer wg.Done()
			go func() { _, _ = cl.Write(make([]byte, sample)) }()
			if _, err := io.ReadFull(cl, make([]byte, sample)); err != nil {
				t.Error(err)
			}
		}(cl)
	}
	wg.Wait()
	// 共用一个桶：两条各往返 16000 字节，合计 64000 字节过桶，约 4 秒；各自一个桶则约 2 秒。
	if elapsed := time.Since(start); elapsed < 3*time.Second {
		t.Fatalf("两个入站没有共用桶：合计 %d 字节往返只用了 %v", 4*sample, elapsed)
	}
}
