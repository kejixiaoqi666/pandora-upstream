package kernel

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 将产品的 443 端点重定向到隔离回环 listener，不放宽生产参数校验。
type flessLoopDialer struct{ address string }

func (d flessLoopDialer) DialContext(ctx context.Context, network string, _ M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, d.address)
}
func (d flessLoopDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

type flessLivePlane struct{}

func (flessLivePlane) DialTCP(ctx context.Context, _ route.Meta, dest M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", dest.String())
}
func (flessLivePlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return net.ListenPacket("udp", "127.0.0.1:0")
}

func TestFlessRealTCPUDP(t *testing.T) {
	for _, carrier := range []string{"direct", "ftps", "webdav"} {
		for _, topology := range []string{"standard", "asymmetric", "relay", "import-mihomo", "import-singbox"} {
			t.Run(carrier+"/"+topology, func(t *testing.T) {
				// import-* 先把 settings 经订阅导入还原，再走标准拓扑。
				format := map[string]string{"import-mihomo": "mihomo", "import-singbox": "sing-box"}[topology]
				if format != "" {
					topology = "standard"
				}
				// 复用已验证的标准 TLS 诱饵站，不复用 AnyTLS 协议适配器。
				decoy, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = decoy.Close() })
				go serveTestTLSDecoy(t, decoy)
				tlsTarget := decoy.Addr().String()
				raw, key, _ := anyTLSRealityRaw(t, tlsTarget)
				raw["carrier"], raw["wire_version"] = carrier, 1
				if topology != "standard" {
					raw["topology"], raw["scope"] = "asymmetric", "01010101010101010101010101010101"
				}
				spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
				cfg, err := ParseRealityServerConfig(raw)
				if err != nil {
					t.Fatal(err)
				}
				listener, err := reality.Listen("tcp", "127.0.0.1:0", cfg, nil, realityHost{})
				if err != nil {
					t.Fatal(err)
				}
				value, err := newFlessAdapter(spec)
				if err != nil {
					t.Fatal(err)
				}
				adapter := value.(*flessAdapter)
				listeners := []flessListener{{listener: listener, carrier: carrier}}
				var downSettings map[string]any
				dialer := outbound.Dialer(flessLoopDialer{listener.Addr().String()})
				if topology != "standard" {
					downRaw, downKey, _ := anyTLSRealityRaw(t, tlsTarget)
					downCarrier := map[string]string{"direct": "ftps", "ftps": "webdav", "webdav": "direct"}[carrier]
					downRaw["server_names"], downRaw["short_ids"] = []string{"down.example.com"}, []string{"0102030405060708"}
					downCfg, err := ParseRealityServerConfig(downRaw)
					if err != nil {
						t.Fatal(err)
					}
					downListener, err := reality.Listen("tcp", "127.0.0.1:0", downCfg, nil, realityHost{})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = downListener.Close() })
					listeners = append(listeners, flessListener{listener: downListener, carrier: downCarrier})
					extra := map[string]any{"listen": "127.0.0.2", "carrier": downCarrier, "dest": tlsTarget,
						"server_names": downRaw["server_names"], "short_ids": downRaw["short_ids"], "private_key": downRaw["private_key"]}
					raw["additional_listeners"] = []any{extra}
					downSettings = map[string]any{"server": "down.example.test", "server_port": 443, "server_name": "down.example.com",
						"public_key": base64.RawURLEncoding.EncodeToString(downKey.PublicKey().Bytes()), "short_id": "0102030405060708", "carrier": downCarrier}
					dialer = flessEndpointDialer{flessLoopDialer: flessLoopDialer{listener.Addr().String()}, down: downListener.Addr().String()}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				if err := adapter.AddUsers([]core.User{{ID: 9901, UUID: "public-fless-fixture"}}); err != nil {
					t.Fatal(err)
				}
				recorder := newConnErrorRecorder()
				var relayEndpoint *flessListener
				var relayEntryConfig map[string]any
				if topology == "relay" {
					relayEndpoint = &listeners[1]
					listeners = listeners[:1]
					delete(raw, "additional_listeners")
					ownerConfig, entryConfig := flessRelayPKI(t, net.JoinHostPort("127.0.0.1", reserveTCPPortText(t)))
					raw["relay"], relayEntryConfig = ownerConfig, entryConfig
				}
				if err := adapter.startListeners(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}, OnConnError: recorder.hook}, listeners); err != nil {
					t.Fatal(err)
				}
				defer adapter.Close()
				if relayEndpoint != nil {
					attachFlessRelayEntry(t, ctx, spec, *relayEndpoint, relayEntryConfig)
				}
				settings := map[string]any{"server": "node.example.test", "server_port": 443, "server_name": "example.com", "password": "public-fless-fixture", "public_key": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), "short_id": "0908070605040302", "wire_version": 1, "carrier": carrier}
				// 每个carrier覆盖开/关分写；非对称两方向分别走真实握手。
				settings["fragment"] = topology != "standard"
				if topology != "standard" {
					downSettings["fragment"] = true
					settings["topology"], settings["scope"], settings["user_id"] = "asymmetric", raw["scope"], 9901
					settings["downlink"] = downSettings
				}
				client, err := outbound.New(outbound.Options{Type: "fless", Tag: "fixture", Settings: importedSettings(t, "fless", settings, format), Dialer: dialer})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				tcpTarget, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer tcpTarget.Close()
				serverDone := make(chan error, 1)
				go func() {
					conn, err := tcpTarget.Accept()
					if err != nil {
						serverDone <- err
						return
					}
					defer conn.Close()
					_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
					body, err := io.ReadAll(conn)
					if err == nil {
						_, err = conn.Write(append([]byte("reply:"), body...))
					}
					serverDone <- err
				}()
				conn, err := client.DialTCP(ctx, M.ParseSocksaddr(tcpTarget.Addr().String()))
				if err != nil {
					t.Fatal(err)
				}
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				if _, err := io.WriteString(conn, "upload"); err != nil {
					t.Fatal(err)
				}
				if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(conn)
				_ = conn.Close()
				if err != nil || string(got) != "reply:upload" {
					t.Fatalf("TCP=%q err=%v", got, err)
				}
				if err := <-serverDone; err != nil {
					t.Fatal(err)
				}
				refused, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				refusedAddr := refused.Addr().String()
				_ = refused.Close()
				if c, err := client.DialTCP(ctx, M.ParseSocksaddr(refusedAddr)); err == nil {
					_ = c.Close()
					t.Fatal("目标拒绝仍报告成功")
				}
				recorder.wait(t, "fless", StageSession, "")
				udpTarget, err := net.ListenPacket("udp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer udpTarget.Close()
				go func() {
					var b [4096]byte
					for {
						n, addr, err := udpTarget.ReadFrom(b[:])
						if err != nil {
							return
						}
						_, _ = udpTarget.WriteTo(b[:n], addr)
					}
				}()
				packet, err := client.ListenUDP(ctx, M.ParseSocksaddr(udpTarget.LocalAddr().String()))
				if err != nil {
					t.Fatal(err)
				}
				defer packet.Close()
				_ = packet.SetDeadline(time.Now().Add(5 * time.Second))
				for _, size := range []int{64, 1200, 3000} {
					payload := make([]byte, size)
					copy(payload, strconv.Itoa(size))
					if _, err := packet.WriteTo(payload, udpTarget.LocalAddr()); err != nil {
						t.Fatal(err)
					}
					got := make([]byte, 4096)
					n, source, err := packet.ReadFrom(got)
					if err != nil || string(got[:n]) != string(payload) || source.String() != udpTarget.LocalAddr().String() {
						t.Fatalf("UDP n=%d err=%v source=%v", n, err, source)
					}
				}
				// 认证过的连接不占认证前名额：名额满了只会踢认证前的连接
				adapter.preauth.mu.Lock()
				held := adapter.preauth.all.Len()
				adapter.preauth.mu.Unlock()
				if held != 0 {
					t.Fatalf("会话建立后仍占 %d 个认证前名额", held)
				}
				if topology != "standard" {
					verifyFlessFragmentRejectsInvalidSecurity(t, settings, dialer)
					verifyFlessConcurrentEndpoints(t, ctx, adapter, settings, dialer)
					verifyFlessTCPMigration(t, ctx, client)
					if err := client.(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
						t.Fatal(err)
					}
					if _, err := packet.WriteTo([]byte("migrated"), udpTarget.LocalAddr()); err != nil {
						t.Fatal(err)
					}
					var got [64]byte
					if n, _, err := packet.ReadFrom(got[:]); err != nil || string(got[:n]) != "migrated" {
						t.Fatalf("迁移后原UDP关联失败：%v", err)
					}
				}
				traffic, err := adapter.SnapshotTraffic()
				if err != nil || len(traffic) == 0 {
					t.Fatalf("流量缺失：%v", err)
				}
				if err := adapter.UpsertUsers([]core.User{{ID: 9901, UUID: "replacement-public-fless-fixture"}}); err != nil {
					t.Fatal(err)
				}
				_ = packet.SetReadDeadline(time.Now().Add(time.Second))
				if _, _, err := packet.ReadFrom(make([]byte, 4096)); err == nil {
					t.Fatal("换凭据后旧会话仍能读 UDP")
				} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
					t.Fatal("换凭据仅等到超时，未关闭旧会话")
				}
				if _, err := client.ListenUDP(ctx, M.ParseSocksaddr(udpTarget.LocalAddr().String())); err == nil {
					t.Fatal("旧凭据仍可创建关联")
				}
				settings["password"] = "replacement-public-fless-fixture"
				fresh, err := outbound.New(outbound.Options{Type: "fless", Tag: "replacement", Settings: settings, Dialer: dialer})
				if err != nil {
					t.Fatal(err)
				}
				defer fresh.Close()
				replacement, err := fresh.ListenUDP(ctx, M.ParseSocksaddr(udpTarget.LocalAddr().String()))
				if err != nil {
					t.Fatal(err)
				}
				defer replacement.Close()
				_ = replacement.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := replacement.WriteTo([]byte("replacement"), udpTarget.LocalAddr()); err != nil {
					t.Fatal(err)
				}
				var reply [64]byte
				if n, _, err := replacement.ReadFrom(reply[:]); err != nil || string(reply[:n]) != "replacement" {
					t.Fatalf("新凭据未恢复往返：%v", err)
				}
				if err := adapter.DelUsers([]string{"replacement-public-fless-fixture"}); err != nil {
					t.Fatal(err)
				}
				if _, _, err := replacement.ReadFrom(reply[:]); err == nil {
					t.Fatal("删除用户未断线")
				} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
					t.Fatal("删除用户未主动断线")
				}
				if err := adapter.Close(); err != nil {
					t.Fatal(err)
				}
				if liveSessionsOf(adapter) != 0 || len(adapter.OnlineIPs()) != 0 {
					t.Fatal("关闭后仍遗留会话或在线设备")
				}
			})
		}
	}
}
