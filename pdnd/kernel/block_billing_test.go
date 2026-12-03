package kernel

// 凡被超限或规则拦截的连接，一律不扣用户流量（xiaobai 12-03 定的守卫）。经真入站、真 NativeCore 跑三格：
//   - 直连对照：同样的客户端字节放行，用户计到的上行正好等于目标收到的字节（证明这条路真有流量、计费口径对）；
//   - 嗅探后拦截：分流规则按应用层协议拦（TCP「bittorrent → 拦截」、UDP「quic → 拦截」），要先嗅探才判得出；
//   - 超限：用户的连接数名额已占满（conn_quota.go），新连接被拒。
// 后两格目标一个字节都收不到，用户计到的上下行都是 0。用户与口令全是虚构的。

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	apicommon "github.com/enfein/mieru/v3/apis/common"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

// blockBillingCase 是一格：routing 为 nil 时全部直连；occupy 为真时先把用户唯一的名额占掉。
type blockBillingCase struct {
	name    string
	routing *core.Routing
	occupy  bool
	allowed bool // 期望目标收到字节、用户计上行
}

func blockBillingCases(appProtocol string) []blockBillingCase {
	rule := func(tag string) *core.Routing {
		return &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"app_protocol": appProtocol}, OutboundTag: tag}}}
	}
	return []blockBillingCase{
		{"直连对照", rule(DirectTag), false, true},
		{"嗅探后拦截", rule(BlockTag), false, false},
		{"超限", nil, true, false},
	}
}

// billedTraffic 累计 tag 下 uid 的上下行（GetTraffic 取增量并清零），等到 settle 期间不再变化才返回。
func billedTraffic(t *testing.T, c *NativeCore, tag string, uid int64, settle time.Duration) (up, down int64) {
	t.Helper()
	deadline := time.Now().Add(settle)
	for {
		tr, err := c.GetTraffic(tag)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range tr {
			if u.ID == uid {
				up += u.Upload
				down += u.Download
			}
		}
		if time.Now().After(deadline) {
			return up, down
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// occupyQuota 把用户唯一的名额占掉（测试结束还），之后这个用户的新连接都超限。
func occupyQuota(t *testing.T, c *NativeCore, tag string, uid int64) {
	t.Helper()
	release, ok := c.connQuotaFor(tag).acquire(uid)
	if !ok || release == nil {
		t.Fatal("占名额失败")
	}
	t.Cleanup(release)
	if _, ok := c.connQuotaFor(tag).acquire(uid); ok {
		t.Fatal("名额应已占满（上限 1）")
	}
}

func TestBlockedTCPNotBilled(t *testing.T) {
	handshake := append([]byte("\x13BitTorrent protocol"), make([]byte, 48)...)
	for _, proto := range lifecycleProtos() {
		for _, tc := range blockBillingCases("bittorrent") {
			t.Run(proto.name+"/"+tc.name, func(t *testing.T) {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ln.Close() })
				var received atomic.Int64
				go func() {
					for {
						conn, err := ln.Accept()
						if err != nil {
							return
						}
						go func() {
							defer conn.Close()
							n, _ := io.Copy(io.Discard, conn)
							received.Add(n)
						}()
					}
				}()
				user := proto.user(0)
				user.ConnLimit = 1
				p := proto
				p.routing = tc.routing
				c, port, tag := startLifecycleCore(t, p, []core.User{user})
				if tc.occupy {
					occupyQuota(t, c, tag, user.ID)
				}
				if conn, err := proto.dial(port, user, ln.Addr().(*net.TCPAddr)); err == nil {
					_, _ = conn.Write(handshake)
					time.Sleep(200 * time.Millisecond) // 嗅探认出 BitTorrent、建上游或被拒
					_ = conn.Close()
				} else if tc.allowed {
					t.Fatal(err)
				}
				var got int64
				if tc.allowed {
					if ok, why := waitFor(3*time.Second, func() (bool, string) {
						got = received.Load()
						return got == int64(len(handshake)), fmt.Sprintf("目标收到 %d 字节，期望 %d", got, len(handshake))
					}); !ok {
						t.Fatal(why)
					}
				}
				up, down := billedTraffic(t, c, tag, user.ID, 300*time.Millisecond)
				if got = received.Load(); !tc.allowed && got != 0 {
					t.Fatalf("被拒的连接，目标收到了 %d 字节", got)
				}
				if up != got || (!tc.allowed && down != 0) {
					t.Fatalf("用户计上行 %d、下行 %d，目标收到 %d 字节（被拒的连接应一律 0）", up, down, got)
				}
			})
		}
	}
}

func TestBlockedUDPNotBilled(t *testing.T) {
	sink, err := net.ListenPacket("udp", ":0") // 双栈：localhost 解析出哪一族都收得到
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	var received atomic.Int64
	go func() {
		buf := make([]byte, 4096)
		for {
			n, _, err := sink.ReadFrom(buf)
			if err != nil {
				return
			}
			received.Add(int64(n))
		}
	}()
	// 目标写成域名：流式封装的客户端夹具（Trojan、VLESS、Juicity）按域名带目标。
	target := M.Socksaddr{Fqdn: "localhost", Port: uint16(sink.LocalAddr().(*net.UDPAddr).Port)}
	initials := sniffQUICInitials(t, "www.example.com")
	var want int64
	for _, p := range initials {
		want += int64(len(p))
	}
	for _, proto := range udpFamilyProtos(target) {
		for _, tc := range blockBillingCases("quic") {
			t.Run(proto.name+"/"+tc.name, func(t *testing.T) {
				user := core.User{ID: 7400, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7400", ConnLimit: 1}
				c, port, tag := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: tc.routing}, []core.User{user})
				if tc.occupy {
					occupyQuota(t, c, tag, user.ID)
				}
				received.Store(0)
				pc := proto.open(t, proto.inbound, port, user)
				// 同一个目标连发两轮：第二轮撞上第一轮留下的（被拒的）会话状态也不该计费、不该断。
				for range 2 {
					for _, p := range initials {
						_, _ = pc.WriteTo(p, target)
						time.Sleep(2 * time.Millisecond)
					}
					time.Sleep(50 * time.Millisecond)
				}
				var got int64
				if tc.allowed {
					// 只要求收到了：VMess XUDP 的客户端夹具连发时只送出第一包（不带规则也一样），对照只为证明这条路通、计费等于收到的
					if ok, why := waitFor(3*time.Second, func() (bool, string) {
						got = received.Load()
						return got > 0 && got%int64(len(initials[0])) == 0, fmt.Sprintf("目标收到 %d 字节（发出 %d）", got, 2*want)
					}); !ok {
						t.Fatal(why)
					}
				}
				up, down := billedTraffic(t, c, tag, user.ID, 300*time.Millisecond)
				if got = received.Load(); !tc.allowed && got != 0 {
					t.Fatalf("被拒的连接，目标收到了 %d 字节", got)
				}
				if up != got || (!tc.allowed && down != 0) {
					t.Fatalf("用户计上行 %d、下行 %d，目标收到 %d 字节（被拒的连接应一律 0）", up, down, got)
				}
			})
		}
	}
}

// mieru 走自己的会话层（core/mieru），TCP 与 UDP（UDP ASSOCIATE 隧道）各跑同样三格。直连对照同时守着「分流里有
// 应用层协议条件时 mieru TCP 连得上」（嗅探包装的 LocalAddr 曾是空 IP，SOCKS5 应答写不出去），以及 mieru 按负载
// 计费（12-03 定）：SOCKS5 应答与 UDP 封帧不计，计到的上行正好是目标收到的字节。改前按整条隧道计，三格都红：
// 被拦截的 TCP 计 68 字节、被拦截与超限的 UDP 计 5176 字节（目标都收 0），直连对照多计应答与封帧。

func TestBlockedMieruNotBilled(t *testing.T) {
	handshake := append([]byte("\x13BitTorrent protocol"), make([]byte, 48)...)
	initials := sniffQUICInitials(t, "www.example.com")
	for _, network := range []string{"tcp", "udp"} {
		appProtocol := map[string]string{"tcp": "bittorrent", "udp": "quic"}[network]
		for _, tc := range blockBillingCases(appProtocol) {
			t.Run(network+"/"+tc.name, func(t *testing.T) {
				var received atomic.Int64
				var target net.Addr
				if network == "tcp" {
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
							go func() { // 回显：放行时下行也要正好计到回给客户端的字节
								defer conn.Close()
								buf := make([]byte, 4096)
								for {
									n, err := conn.Read(buf)
									if n > 0 {
										received.Add(int64(n))
										_, _ = conn.Write(buf[:n])
									}
									if err != nil {
										return
									}
								}
							}()
						}
					}()
					target = ln.Addr()
				} else {
					sink, err := net.ListenPacket("udp", "127.0.0.1:0")
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = sink.Close() })
					go func() {
						buf := make([]byte, 4096)
						for {
							n, from, err := sink.ReadFrom(buf)
							if err != nil {
								return
							}
							received.Add(int64(n))
							_, _ = sink.WriteTo(buf[:n], from) // 回显
						}
					}()
					target = sink.LocalAddr()
				}
				user := core.User{ID: 7410, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f7410", ConnLimit: 1}
				q := newQuotaCore(t)
				q.routing = tc.routing
				tag := "bb-mieru-" + network
				port := q.add(tag, "mieru", map[string]any{"transport": "tcp"}, []core.User{user})
				if tc.occupy {
					occupyQuota(t, q.c, tag, user.ID)
				}
				client := startMieruQuotaClient(t, port, user)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if conn, err := client.DialContext(ctx, target); err == nil {
					if network == "tcp" {
						_, _ = conn.Write(handshake)
					} else {
						pc := apicommon.NewUDPAssociateWrapper(apicommon.NewPacketOverStreamTunnel(conn))
						for range 2 {
							for _, p := range initials {
								_, _ = pc.WriteTo(p, M.SocksaddrFromNet(target))
								time.Sleep(2 * time.Millisecond)
							}
							time.Sleep(50 * time.Millisecond)
						}
					}
					time.Sleep(200 * time.Millisecond)
					_ = conn.Close()
				} else if tc.allowed {
					t.Fatal(err)
				}
				var got int64
				if tc.allowed {
					if ok, why := waitFor(3*time.Second, func() (bool, string) {
						got = received.Load()
						return got > 0, "目标没收到字节"
					}); !ok {
						t.Fatal(why)
					}
				}
				up, down := billedTraffic(t, q.c, tag, user.ID, 300*time.Millisecond)
				if got = received.Load(); !tc.allowed && got != 0 {
					t.Fatalf("被拒的连接，目标收到了 %d 字节", got)
				}
				if up != got || down != got {
					t.Fatalf("用户计上行 %d、下行 %d，目标收到并回显 %d 字节（上下行都应等于它，被拒的连接一律 0）", up, down, got)
				}
			})
		}
	}
}
