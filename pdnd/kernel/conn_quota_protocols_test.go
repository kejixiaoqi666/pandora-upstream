package kernel

// 按用户连接数上限的逐路径接线（conn_quota.go）：mieru 自己管连接，用真 mieru 客户端确认 TCP 与 UDP 都带用户 ID 进名额；
// Shadowsocks（经典与 2022）只改上限时不换用户记录，已开的 UDP 会话不被取消（GPT 审查阻塞 2、应改 4）；
// 拨号失败（TCP 与 UDP）当场还名额、增量 AddUsers 新加的用户照样受限（Opus 审查应改 1.1、1.2）。用户与口令全是虚构的。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	mieruclient "github.com/enfein/mieru/v3/apis/client"
	apicommon "github.com/enfein/mieru/v3/apis/common"
	mierupb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	M "github.com/sagernet/sing/common/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// mieru 的 TCP 与 UDP（经这条 mieru 流承载的 UDP associate）：上限 1 时第二条被拒，关掉第一条后能再开。
func TestConnQuotaMieruRealClient(t *testing.T) {
	for _, network := range []string{"tcp", "udp"} {
		t.Run(network, func(t *testing.T) {
			user := core.User{ID: 6700, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6700", ConnLimit: 1}
			q := newQuotaCore(t)
			tag := "cq-mieru-" + network
			port := q.add(tag, "mieru", map[string]any{"transport": "tcp"}, []core.User{user})
			client := startMieruQuotaClient(t, port, user)
			tcpEcho := startLifecycleEcho(t, false)
			udpEcho := startUDPWiringEcho(t)
			open := func(label string) (net.Conn, error) {
				var target net.Addr = tcpEcho.addr()
				if network == "udp" {
					target = udpEcho.addr()
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				c, err := client.DialContext(ctx, target)
				if err != nil {
					return nil, err
				}
				if network == "tcp" {
					err = echoOnce(c, label)
				} else {
					err = deviceWiringUDPEcho(apicommon.NewUDPAssociateWrapper(apicommon.NewPacketOverStreamTunnel(c)), M.SocksaddrFromNet(target), udpEcho.nextPayload())
				}
				if err != nil {
					_ = c.Close()
					return nil, err
				}
				return c, nil
			}
			first, err := open("m-1")
			if err != nil {
				t.Fatalf("第 1 条应放行：%v", err)
			}
			q.waitOpen(tag, user.ID, 1)
			// 上限 1 时连开 3 条只放行 1 条（#118 Opus 审查阻塞 B1 的探针：mieru 的 route.Meta 不带 UserID 时 3 条全放行）。
			for _, label := range []string{"m-2", "m-2b"} {
				if c, err := open(label); err == nil {
					_ = c.Close()
					t.Fatalf("上限 1、开着 1 条，%s 应被拒", label)
				}
			}
			_ = first.Close()
			q.waitOpen(tag, user.ID, 0)
			again, err := open("m-3")
			if err != nil {
				t.Fatalf("关掉之后应能再开：%v", err)
			}
			_ = again.Close()
		})
	}
}

// startMieruQuotaClient 起一个连本机 port 的真 mieru 客户端（TCP 传输），测试结束停掉。
func startMieruQuotaClient(t *testing.T, port int, user core.User) mieruclient.Client {
	t.Helper()
	client := mieruclient.NewClient()
	profile := &mierupb.ClientProfile{
		ProfileName: proto.String("conn-quota"),
		User:        &mierupb.User{Name: proto.String(user.UUID), Password: proto.String(user.UUID)},
		Servers: []*mierupb.ServerEndpoint{{
			IpAddress:    proto.String("127.0.0.1"),
			PortBindings: []*mierupb.PortBinding{{Port: proto.Int32(int32(port)), Protocol: mierupb.TransportProtocol_TCP.Enum()}}, //nolint:gosec // 本机端口
		}},
	}
	if err := client.Store(&mieruclient.ClientConfig{Profile: profile}); err != nil {
		t.Fatal(err)
	}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Stop() })
	return client
}

// 只改连接数上限（2 → 1）：Shadowsocks 不换用户记录，已开的 UDP 会话不取消、照用原来的上游，占着的名额不变。
func TestConnQuotaSSLimitChangeKeepsUDPSession(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		dial func(t *testing.T, adapter any, user core.User) net.PacketConn
		hub  func(adapter any) *ssUDPHub
	}{
		{
			name: "classic",
			raw:  map[string]any{"method": "aes-128-gcm"},
			dial: func(t *testing.T, adapter any, user core.User) net.PacketConn {
				return lifecycleSSUDPClient(t, adapter.(*shadowsocksAdapter), user.UUID)
			},
			hub: func(adapter any) *ssUDPHub { return &adapter.(*shadowsocksAdapter).ssUDPHub },
		},
		{
			name: "2022",
			raw:  map[string]any{"method": "2022-blake3-aes-128-gcm", "password": base64.StdEncoding.EncodeToString(ss2022TestIPSK(16))},
			dial: func(t *testing.T, adapter any, user core.User) net.PacketConn {
				a := adapter.(*ss2022Adapter)
				pc := ss2022UDPTestClient(t, a, "2022-blake3-aes-128-gcm", ss2022TestClientPSKs(a, user.UUID), nil)
				t.Cleanup(func() {
					if c, ok := pc.(io.Closer); ok {
						_ = c.Close()
					}
				})
				return pc
			},
			hub: func(adapter any) *ssUDPHub { return &adapter.(*ss2022Adapter).ssUDPHub },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user := core.User{ID: 6800, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6800", ConnLimit: 2}
			q := newQuotaCore(t)
			tag := "cq-ss-" + tc.name
			q.add(tag, "shadowsocks", tc.raw, []core.User{user})
			adapter := any(q.c.inbounds[tag].adapter)
			echo := startUDPWiringEcho(t)
			pc := tc.dial(t, adapter, user)
			if err := lifecycleSSUDPRoundTrip(pc, echo.addr(), "before", 2*time.Second); err != nil {
				t.Fatal(err)
			}
			q.waitOpen(tag, user.ID, 1)
			hub := tc.hub(adapter)
			hub.udpMu.Lock()
			var old *ssUDPSession
			for _, list := range hub.udp {
				for _, s := range list {
					old = s
				}
			}
			hub.udpMu.Unlock()
			if old == nil {
				t.Fatal("没有 UDP 会话")
			}
			lowered := user
			lowered.ConnLimit = 1
			if err := q.c.UpsertUsers(tag, []core.User{lowered}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if err := lifecycleSSUDPRoundTrip(pc, echo.addr(), fmt.Sprintf("after-%d", i), 2*time.Second); err != nil {
					t.Fatalf("只改上限后已开的 UDP 会话不能继续回显：%v", err)
				}
			}
			if old.ctx.Err() != nil {
				t.Fatal("只改上限取消了已开的 UDP 会话（回显来自重建的上游）")
			}
			if n := q.c.connQuotaFor(tag).openFor(user.ID); n != 1 {
				t.Fatalf("占着 %d 个名额，期望仍是原来那 1 个", n)
			}
		})
	}
}

// 拨号失败当场还：分流指向拦截出站时 DialTCP 与 ListenUDP 都失败（经真 Runtime 与出站集合），每次失败后名额仍是 0。
// 不还的话上限 1 的用户第一次失败就把名额占死，之后每次都报的是「已达上限」而不是拨号失败。
func TestConnQuotaDialFailureReleasesTCPAndUDP(t *testing.T) {
	rt, err := Build(&core.Routing{Final: BlockTag})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	const uid = 6900
	quota := &connQuota{}
	quota.setUsers([]core.User{{ID: uid, ConnLimit: 1}})
	plane := &routedDataPlane{current: rt, tag: "cq-fail", quota: quota}
	dest := M.SocksaddrFrom(netip.MustParseAddr("192.0.2.10"), 53)
	for _, network := range []string{"tcp", "udp"} {
		meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: network, Protocol: "vless", UserID: uid}
		for i := 0; i < 3; i++ {
			if network == "tcp" {
				_, err = plane.DialTCP(context.Background(), meta, dest)
			} else {
				_, err = plane.ListenUDP(context.Background(), meta, dest)
			}
			if err == nil {
				t.Fatalf("%s 第 %d 次：拦截出站应拨号失败", network, i+1)
			}
			if errors.Is(err, errConnLimit) {
				t.Fatalf("%s 第 %d 次报了已达上限：前一次失败没还名额", network, i+1)
			}
			if n := quota.openFor(uid); n != 0 {
				t.Fatalf("%s 第 %d 次失败后占着 %d 条，应为 0", network, i+1, n)
			}
		}
	}
}

// 增量 AddUsers 新加的用户：上限在适配器认人之前写进名额表，第一条就受限（上限 1，第 2 条被拒）。
func TestConnQuotaAddUsersNewUserLimited(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	old := core.User{ID: 6950, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6950"}
	added := core.User{ID: 6951, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6951", ConnLimit: 1}
	q := newQuotaCore(t)
	port := q.add("cq-add", "vless", map[string]any{"network": "tcp"}, []core.User{old})
	if err := q.c.AddUsers("cq-add", []core.User{added}); err != nil {
		t.Fatal(err)
	}
	first, err := openVLESS(port, added, echo.addr(), "add-1")
	if err != nil {
		t.Fatalf("新加的用户第 1 条应放行：%v", err)
	}
	defer func() { _ = first.Close() }()
	q.waitOpen("cq-add", added.ID, 1)
	if c, err := openVLESS(port, added, echo.addr(), "add-2"); err == nil {
		_ = c.Close()
		t.Fatal("AddUsers 新加的用户上限 1，第 2 条应被拒")
	}
}

// 被上限拒的连接不计审计命中：名额在分流之前占，拒掉的连接不过规则表（#118 Opus 增量复审应改 S1）。
// 上限 1、一条带审计的规则：开 1 条、第 2 条被拒，命中只有 1 次。把 countAudit 挪到 acquire 之前，这里是 2 次。
func TestConnQuotaRejectedNotCountedInAudit(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 7200, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f7200", ConnLimit: 1}
	q := newQuotaCore(t)
	const tag = "cq-audit"
	port := reserveTCPAndUDPPort(t)
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"network": []any{"tcp"}}, OutboundTag: DirectTag, Audit: 5}}}
	cfg := &core.InboundConfig{Tag: tag, Protocol: "vless", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"network": "tcp"}}
	if err := q.c.ApplyInboundWithUsers(cfg, routing, []core.User{user}); err != nil {
		t.Fatal(err)
	}
	first, err := openVLESS(port, user, echo.addr(), "audit-1")
	if err != nil {
		t.Fatalf("第 1 条应放行：%v", err)
	}
	defer func() { _ = first.Close() }()
	q.waitOpen(tag, user.ID, 1)
	if c, err := openVLESS(port, user, echo.addr(), "audit-2"); err == nil {
		_ = c.Close()
		t.Fatal("上限 1，第 2 条应被拒")
	}
	hits := q.c.TakeAuditHits(tag)
	if len(hits) != 1 || hits[0].UserID != user.ID || hits[0].AuditID != 5 || hits[0].Hits != 1 {
		t.Fatalf("审计命中应只有放行的那 1 次：%+v", hits)
	}
}
