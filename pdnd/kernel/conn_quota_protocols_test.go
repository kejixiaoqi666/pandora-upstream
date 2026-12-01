package kernel

// 按用户连接数上限的逐协议接线（conn_quota.go）：mieru 自己管连接，用真 mieru 客户端确认 TCP 与 UDP 都带用户 ID 进名额；
// Shadowsocks（经典与 2022）只改上限时不换用户记录，已开的 UDP 会话不被取消（GPT 审查阻塞 2、应改 4）。用户与口令全是虚构的。

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	mieruclient "github.com/enfein/mieru/v3/apis/client"
	apicommon "github.com/enfein/mieru/v3/apis/common"
	mierupb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	M "github.com/sagernet/sing/common/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/aegispanel/nodeagent/core"
)

// mieru 的 TCP 与 UDP（经这条 mieru 流承载的 UDP associate）：上限 1 时第二条被拒，关掉第一条后能再开。
func TestConnQuotaMieruRealClient(t *testing.T) {
	for _, network := range []string{"tcp", "udp"} {
		t.Run(network, func(t *testing.T) {
			user := core.User{ID: 6700, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6700", ConnLimit: 1}
			q := newQuotaCore(t)
			tag := "cq-mieru-" + network
			port := q.add(tag, "mieru", map[string]any{"transport": "tcp"}, []core.User{user})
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
			if c, err := open("m-2"); err == nil {
				_ = c.Close()
				t.Fatal("上限 1、开着 1 条，第 2 条应被拒")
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
