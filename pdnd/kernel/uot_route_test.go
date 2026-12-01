package kernel

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	SS "github.com/sagernet/sing-shadowsocks2"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"

	"github.com/aegispanel/nodeagent/core"
)

// UoT 经真实 NativeCore（真 Runtime、真出站、默认私网拦截）走分流：目标的域名原样交给分流层，
// Network 是 udp，解析放在分流之后，与普通 TCP、UDP 一致。改前 sing 的 uot.NewServerConn 先把域名
// 解析成 IP 再交给分流，按域名拦截与按域名选出站都不生效。

// uotRouteProtos 是走 serveUOT 的入站：AnyTLS 直接把一条已认证的子流交给适配器（参考客户端自带
// 数据竞争，只在 interop 门里用），Shadowsocks 经典与 2022 走真 TCP。
var uotRouteProtos = []string{"anytls", "shadowsocks", "shadowsocks-2022"}

// uotRouteSS2022Method 是 shadowsocks-2022 那一项的加密方法。
const uotRouteSS2022Method = "2022-blake3-aes-128-gcm"

func startUOTRouteCore(t *testing.T, proto string, routing *core.Routing, allowPrivate bool, user core.User) (*NativeCore, int, string) {
	t.Helper()
	if allowPrivate {
		allowLoopbackTargets(t)
	}
	port := reserveTCPAndUDPPort(t)
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	raw, protocol := map[string]any{}, proto
	switch proto {
	case "shadowsocks":
		raw["method"] = "aes-128-gcm"
	case "shadowsocks-2022":
		protocol = "shadowsocks"
		raw["method"] = uotRouteSS2022Method
		raw["password"] = base64.StdEncoding.EncodeToString(ss2022TestIPSK(ss2022TestKeyLen(uotRouteSS2022Method)))
	}
	tag := "uot-route-" + proto
	if err := c.ApplyInbound(&core.InboundConfig{Tag: tag, Protocol: protocol, Listen: "127.0.0.1", Port: port, Raw: raw}, routing); err != nil {
		t.Fatal(err)
	}
	if err := c.AddUsers(tag, []core.User{user}); err != nil {
		t.Fatal(err)
	}
	return c, port, tag
}

// openUOTStream 开一条到入站的 UoT 流（v2 魔术地址），返回客户端那一侧读写的原始字节流。
func openUOTStream(t *testing.T, c *NativeCore, proto string, port int, tag string, user core.User) net.Conn {
	return openUOTStreamTo(t, c, proto, port, tag, user, uot.MagicAddress)
}

// openUOTStreamTo 同 openUOTStream，magic 选 v2（uot.MagicAddress）或旧版 v1（uot.LegacyMagicAddress）。
func openUOTStreamTo(t *testing.T, c *NativeCore, proto string, port int, tag string, user core.User, magic string) net.Conn {
	t.Helper()
	switch proto {
	case "anytls":
		a, ok := deviceWiringAdapter(t, c, tag).(*anyTLSAdapter)
		if !ok {
			t.Fatal("不是 AnyTLS 适配器")
		}
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		ctx := auth.ContextWithUser(context.Background(), user.UUID)
		a.NewConnectionEx(ctx, server, M.ParseSocksaddrHostPort("127.0.0.1", 40001), M.Socksaddr{Fqdn: magic}, nil)
		return client
	case "shadowsocks-2022":
		a, ok := deviceWiringAdapter(t, c, tag).(*ss2022Adapter)
		if !ok {
			t.Fatal("不是 SS2022 适配器")
		}
		stream := ss2022DialClient(t, uotRouteSS2022Method, ss2022TestClientPSKs(a, user.UUID), fmt.Sprintf("127.0.0.1:%d", port), M.Socksaddr{Fqdn: magic}, nil)
		t.Cleanup(func() { _ = stream.Close() })
		return stream
	default:
		raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = raw.Close() })
		method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: user.UUID})
		if err != nil {
			t.Fatal(err)
		}
		return method.DialEarlyConn(raw, M.Socksaddr{Fqdn: magic})
	}
}

// uotProbe 经 pc 发一包到 target，wait 内有回显返回 true。
func uotProbe(t *testing.T, pc net.PacketConn, target M.Socksaddr, wait time.Duration) bool {
	t.Helper()
	payload := "probe-" + target.String()
	if _, err := pc.WriteTo([]byte(payload), target); err != nil {
		t.Fatalf("写 %v：%v", target, err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 256)
	for {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return false
			}
			t.Fatalf("读 %v 的回显：%v", target, err)
		}
		if string(buf[:n]) == payload {
			return true
		}
	}
}

func TestUOTRoutesByDomain(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	byName := M.Socksaddr{Fqdn: "localhost", Port: uint16(echo.Port)}
	byIP := M.ParseSocksaddrHostPort("127.0.0.1", uint16(echo.Port))
	// 规则同时限定 network: udp：UoT 的分流元数据若把 Network 填成 tcp，规则同样不命中。
	localhostUDP := map[string]any{"domain": "localhost", "network": "udp"}
	for _, tc := range []struct {
		name         string
		routing      *core.Routing
		allowPrivate bool
		name2, ip    bool // 期望 byName、byIP 有回显
	}{
		// 按域名拦截：域名被拦，同一条流上发往 IP 的照常（流不因一个被拦的包断开）
		{name: "域名拦截", routing: &core.Routing{Routes: []core.Route{{Matcher: localhostUDP, OutboundTag: BlockTag}}}, allowPrivate: true, ip: true},
		// 按域名选出站：兜底是拦截，只有命中域名规则的走直连
		{name: "域名选出站", routing: &core.Routing{Routes: []core.Route{{Matcher: localhostUDP, OutboundTag: DirectTag}}, Final: BlockTag}, allowPrivate: true, name2: true},
		// 默认的私网拦截：域名解析成回环地址同样拦住（解析在分流之后、拦截之前）
		{name: "私网拦截"},
	} {
		for _, proto := range uotRouteProtos {
			t.Run(tc.name+"/"+proto, func(t *testing.T) {
				user := core.User{ID: 6501, UUID: "uot-route-" + proto}
				c, port, tag := startUOTRouteCore(t, proto, tc.routing, tc.allowPrivate, user)
				stream := openUOTStream(t, c, proto, port, tag, user)
				pc, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, byIP)
				if err != nil {
					t.Fatal(err)
				}
				gotName := uotProbe(t, pc, byName, 500*time.Millisecond)
				gotIP := uotProbe(t, pc, byIP, 500*time.Millisecond)
				if gotName != tc.name2 || gotIP != tc.ip {
					t.Fatalf("经 UoT 发往 %v 回显=%v（期望 %v），发往 %v 回显=%v（期望 %v）", byName, gotName, tc.name2, byIP, gotIP, tc.ip)
				}
			})
		}
	}
}

// 同一条 UoT 流上一个目标的域名解析失败，只丢这一个包，后面的包照常（改前整条流错帧断开）。
func TestUOTUnresolvableDomainDropsOnePacket(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	byIP := M.ParseSocksaddrHostPort("127.0.0.1", uint16(echo.Port))
	for _, proto := range uotRouteProtos {
		t.Run(proto, func(t *testing.T) {
			user := core.User{ID: 6502, UUID: "uot-nxdomain-" + proto}
			c, port, tag := startUOTRouteCore(t, proto, nil, true, user)
			stream := openUOTStream(t, c, proto, port, tag, user)
			pc, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, byIP)
			if err != nil {
				t.Fatal(err)
			}
			if !uotProbe(t, pc, byIP, 2*time.Second) {
				t.Fatal("先发往 IP 应有回显")
			}
			bad := M.Socksaddr{Fqdn: "nonexistent.invalid", Port: uint16(echo.Port)}
			if _, err := pc.WriteTo([]byte("lost"), bad); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				if !uotProbe(t, pc, byIP, 2*time.Second) {
					t.Fatalf("解析失败之后第 %d 个发往 IP 的包没回显：整条流被连累", i)
				}
			}
		})
	}
}

// v2 与旧版 v1 都按各自的帧格式收发：适配器把魔术地址认错版本（v1 当 v2 读请求头，或反过来）时这里回不来。
// v2 另有 connect 模式（请求头带固定目标，之后帧里不带地址），sing 的 uot.Client.DialContext 走它。
func TestUOTBothVersions(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	target := M.ParseSocksaddrHostPort("127.0.0.1", uint16(echo.Port))
	for _, proto := range uotRouteProtos {
		for _, v := range []struct {
			name    string
			magic   string
			version uint8
			connect bool
		}{{"v2", uot.MagicAddress, uot.Version, false}, {"v2-connect", uot.MagicAddress, uot.Version, true}, {"v1", uot.LegacyMagicAddress, uot.LegacyVersion, false}} {
			t.Run(proto+"/"+v.name, func(t *testing.T) {
				user := core.User{ID: 6503, UUID: "uot-version-" + proto}
				c, port, tag := startUOTRouteCore(t, proto, nil, true, user)
				stream := openUOTStreamTo(t, c, proto, port, tag, user, v.magic)
				pc, err := (&uot.Client{Version: v.version}).DialConn(stream, v.connect, target)
				if err != nil {
					t.Fatal(err)
				}
				for range 3 {
					if !uotProbe(t, pc, target, 2*time.Second) {
						t.Fatal("没有回显")
					}
				}
			})
		}
	}
}

// onlineDeviceCount 是入站当前记着的这个用户的在线设备数。
func onlineDeviceCount(t *testing.T, c *NativeCore, tag string, uid int64) int {
	t.Helper()
	a, ok := deviceWiringAdapter(t, c, tag).(interface{ OnlineIPs() map[int64][]string })
	if !ok {
		t.Fatal("适配器不报在线设备")
	}
	return len(a.OnlineIPs()[uid])
}

// UoT 流按上行空闲回收，同原生 SS UDP：空闲满 uotDeviceIdleTimeout 先让出在线设备（流还在，再有上行重新占），
// 满 uotIdleTimeout 关整条流、设备归零。改前这条流不设任何期限，一直占着连接、goroutine 与设备名额。
func TestUOTIdleStreamReclaimed(t *testing.T) {
	oldIdle, oldDev := uotIdleTimeout.Load(), uotDeviceIdleTimeout.Load()
	uotIdleTimeout.Store(int64(800 * time.Millisecond))
	uotDeviceIdleTimeout.Store(int64(200 * time.Millisecond))
	t.Cleanup(func() { uotIdleTimeout.Store(oldIdle); uotDeviceIdleTimeout.Store(oldDev) })
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	target := M.ParseSocksaddrHostPort("127.0.0.1", uint16(echo.Port))
	waitDevices := func(t *testing.T, c *NativeCore, tag string, uid int64, want int, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for onlineDeviceCount(t, c, tag, uid) != want {
			if time.Now().After(deadline) {
				t.Fatalf("%v 内在线设备没变成 %d（现在 %d）", within, want, onlineDeviceCount(t, c, tag, uid))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, proto := range uotRouteProtos {
		t.Run(proto, func(t *testing.T) {
			user := core.User{ID: 6504, UUID: "uot-idle-" + proto}
			c, port, tag := startUOTRouteCore(t, proto, nil, true, user)
			stream := openUOTStream(t, c, proto, port, tag, user)
			pc, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, target)
			if err != nil {
				t.Fatal(err)
			}
			if !uotProbe(t, pc, target, 2*time.Second) {
				t.Fatal("没有回显")
			}
			waitDevices(t, c, tag, user.ID, 1, time.Second)
			start := time.Now()
			waitDevices(t, c, tag, user.ID, 0, time.Second) // 上行空闲：先让出设备
			released := time.Since(start)
			if !uotProbe(t, pc, target, 2*time.Second) { // 流还在，再发照常回显，设备重新占上
				t.Fatal("让出设备后流不该断")
			}
			waitDevices(t, c, tag, user.ID, 1, time.Second)
			start = time.Now()
			_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, _, err = pc.ReadFrom(make([]byte, 64)) // 一直空闲：服务端关流，客户端读到结束
			closed := time.Since(start)
			var ne net.Error
			if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
				t.Fatalf("空闲 %v 后流没被服务端关掉：%v", closed, err)
			}
			waitDevices(t, c, tag, user.ID, 0, time.Second)
			t.Logf("空闲 %v 让出设备，再空闲 %v 关流", released, closed)
		})
	}
}
