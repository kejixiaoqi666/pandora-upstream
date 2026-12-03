package kernel

// 按用户连接数上限与「一条会话里有多个 UDP 目标」的协议（mieru、Trojan、Juicity）：一条会话里新目标的上游被上限拒，
// 只丢这一包，会话里已开着的目标照常收发（规则卡「已开的不踢」，#118 Opus 增量复审阻塞 B1）。
// 原来建上游出错就结束整条会话：mieru 报 closed pipe，Trojan 报 EOF，Juicity 的 UDP 流断开。用户与口令全是虚构的。

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	apicommon "github.com/enfein/mieru/v3/apis/common"

	"github.com/aegispanel/nodeagent/core"
)

// checkUDPSessionKeepsOpenTargets：同一条会话先通 A（占 1），再发往 B（被上限 1 拒，或嗅探后被拦截），之后 A 仍然通、名额仍占 1。
// B 的包不该被转发：B 的回显要是回来了，等 A 的回显时会读到它、报「回显不对」。
func checkUDPSessionKeepsOpenTargets(t *testing.T, q *quotaCore, tag string, uid int64, c udpClient) {
	t.Helper()
	a, b := startUDPWiringEcho(t), startUDPWiringEcho(t)
	if err := deviceWiringUDPEcho(c, a.addr(), a.nextPayload()); err != nil {
		t.Fatalf("发往 A 应通：%v", err)
	}
	q.waitOpen(tag, uid, 1)
	// 往 B 发一个真 QUIC 首包（全部 Initial），再补一包：被拒（超限，或嗅探出 quic 后被拦截）的目标若留在会话的
	// 目标表里，补的那包会撞上它的写错误（#117 审查致命 3）。被拦截的目标要收掉、不连累会话。补的只发一包：
	// 多发的会在收掉之后重建 B、又在嗅探中占着名额。
	initials := sniffQUICInitials(t, "www.example.com")
	for _, p := range append(initials, initials[0]) {
		if _, err := c.WriteTo(p, b.addr()); err != nil {
			t.Fatalf("发往 B：%v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := deviceWiringUDPEcho(c, a.addr(), a.nextPayload()); err != nil {
		t.Fatalf("B 被上限拒之后，同一会话里已开着的 A 应仍然通（已开的不踢）：%v", err)
	}
	if n := q.c.connQuotaFor(tag).openFor(uid); n != 1 {
		t.Fatalf("名额占着 %d 条，期望 1（A 那一条）", n)
	}
}

func TestConnQuotaUDPSessionKeepsOpenTargetsMieru(t *testing.T) {
	user := core.User{ID: 7100, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f7100", ConnLimit: 1}
	for _, rc := range quotaRoutings {
		t.Run(rc.name, func(t *testing.T) {
			q := newQuotaCore(t)
			q.routing = rc.routing
			user := user
			if rc.limit > 0 {
				user.ConnLimit = rc.limit
			}
			port := q.add("cq-udp-mieru", "mieru", map[string]any{"transport": "tcp"}, []core.User{user})
			client := startMieruQuotaClient(t, port, user)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			// UDP associate：拨号目标只用来开这条 mieru 流，之后每个包自带目标。
			conn, err := client.DialContext(ctx, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			pc := apicommon.NewUDPAssociateWrapper(apicommon.NewPacketOverStreamTunnel(conn))
			checkUDPSessionKeepsOpenTargets(t, q, "cq-udp-mieru", user.ID, pc)
		})
	}
}

func TestConnQuotaUDPSessionKeepsOpenTargetsTrojan(t *testing.T) {
	user := core.User{ID: 7110, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f7110", ConnLimit: 1}
	for _, rc := range quotaRoutings {
		t.Run(rc.name, func(t *testing.T) {
			q := newQuotaCore(t)
			q.routing = rc.routing
			user := user
			if rc.limit > 0 {
				user.ConnLimit = rc.limit
			}
			port := q.add("cq-udp-trojan", "trojan", map[string]any{}, []core.User{user})
			conn := dialFamilyTCP(t, port)
			// 请求头里的目标不参与转发（每个数据报自带地址），随便填一个。
			address, err := marshalTrojanAddress(vlessDestination{IP: netip.MustParseAddr("127.0.0.1"), Port: 9})
			if err != nil {
				t.Fatal(err)
			}
			header := append([]byte(trojanPasswordProof(user.UUID)+"\r\n"), trojanCommandUDP)
			header = append(append(header, address...), '\r', '\n')
			if _, err := conn.Write(header); err != nil {
				t.Fatal(err)
			}
			scratch := make([]byte, trojanUDPMaxPacket)
			checkUDPSessionKeepsOpenTargets(t, q, "cq-udp-trojan", user.ID, multiTargetUDP{
				deadline: conn.SetReadDeadline,
				send: func(p []byte, to netip.AddrPort) error {
					return writeTrojanUDPPacket(conn, vlessDestination{IP: to.Addr(), Port: to.Port()}, p)
				},
				recv: func() ([]byte, error) {
					_, payload, err := readTrojanUDPPacket(conn, scratch)
					return payload, err
				},
			})
		})
	}
}

func TestConnQuotaUDPSessionKeepsOpenTargetsJuicity(t *testing.T) {
	user := core.User{ID: 7120, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f7120", ConnLimit: 1}
	for _, rc := range quotaRoutings {
		t.Run(rc.name, func(t *testing.T) {
			q := newQuotaCore(t)
			q.routing = rc.routing
			user := user
			if rc.limit > 0 {
				user.ConnLimit = rc.limit
			}
			port := q.add("cq-udp-juicity", "juicity", juicityFamilyRaw(t), []core.User{user})
			stream := openJuicityUDPStream(t, dialJuicityClient(t, port, user.UUID))
			checkUDPSessionKeepsOpenTargets(t, q, "cq-udp-juicity", user.ID, multiTargetUDP{
				deadline: stream.SetReadDeadline,
				send: func(p []byte, to netip.AddrPort) error {
					_, err := stream.Write(marshalJuicityPacket(juicityAddress{Host: to.Addr().String(), Port: to.Port()}, p))
					return err
				},
				recv: func() ([]byte, error) {
					_, payload, err := readJuicityPacket(stream)
					return payload, err
				},
			})
		})
	}
}

// multiTargetUDP 是流式封装的 UDP 客户端（Trojan、Juicity），每个包按 WriteTo 的地址带目标。
type multiTargetUDP struct {
	deadline func(time.Time) error
	send     func(p []byte, to netip.AddrPort) error
	recv     func() ([]byte, error)
}

func (c multiTargetUDP) WriteTo(p []byte, addr net.Addr) (int, error) {
	return len(p), c.send(p, addr.(*net.UDPAddr).AddrPort())
}
func (c multiTargetUDP) SetReadDeadline(t time.Time) error { return c.deadline(t) }
func (c multiTargetUDP) ReadFrom(p []byte) (int, net.Addr, error) {
	b, err := c.recv()
	return copy(p, b), nil, err
}
