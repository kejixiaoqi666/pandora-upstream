package kernel

// 被拦截或超限的 UDP 不扣用户流量，经真入站、真 NativeCore，九种 UDP 路径各三格。
// 每种协议只起一个内核、一个入站：三格各用自己的用户与自己的目标，分流按目标端口区分直连对照与嗅探后拦截，
// 所以三格并行跑、互不相扰。用户与口令全是虚构的。

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

// udBlockAudit 是「嗅探后拦截」那条规则的审计编号：嗅探定下来、判成拦截时计一次，用作「第一轮已经处理完」的信号。
const udBlockAudit = 931

// udLedger 汇总一个入站各用户的流量与审计命中。GetTraffic、TakeAuditHits 取的是整个入站的增量并清零，
// 并行的格子共用一个入站，所以统一经它取、按用户累加。
type udLedger struct {
	c      *NativeCore
	tag    string
	mu     sync.Mutex
	up     map[int64]int64
	down   map[int64]int64
	audits map[int64]uint64
}

func newUDLedger(c *NativeCore, tag string) *udLedger {
	return &udLedger{c: c, tag: tag, up: map[int64]int64{}, down: map[int64]int64{}, audits: map[int64]uint64{}}
}

// read 取一次增量，返回 uid 累计到现在的上下行与拦截规则的命中数。
func (l *udLedger) read(t *testing.T, uid int64) (up, down int64, blockHits uint64) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	tr, err := l.c.GetTraffic(l.tag)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range tr {
		l.up[u.ID] += u.Upload
		l.down[u.ID] += u.Download
	}
	for _, h := range l.c.TakeAuditHits(l.tag) {
		if h.AuditID == udBlockAudit {
			l.audits[h.UserID] += h.Hits
		}
	}
	return l.up[uid], l.down[uid], l.audits[uid]
}

// udSink 是 UDP 目标，记收到的字节数并原样回送：VMess XUDP 每个包建完上游要等 2 秒回包，有回包就不用等满，
// 收尾关入站时不被它拖住。
type udSink struct {
	pc       net.PacketConn
	received atomic.Int64
}

func newUDSink(t *testing.T) *udSink {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &udSink{pc: pc}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			s.received.Add(int64(n))
			_, _ = pc.WriteTo(buf[:n], from)
		}
	}()
	return s
}

func (s *udSink) addr() M.Socksaddr { return M.SocksaddrFromNet(s.pc.LocalAddr()) }

// udQuietWindow 是判「没有字节、没有计费」时最后再看的一段：发完两轮以后，看这段时间里有没有字节到目标、有没有
// 计费。超限那一格没有正面信号（当场拒、什么都不发生），错的实现最慢在嗅探超时（VMess XUDP 每包都等满）之后
// 才发包、计费，所以要比嗅探超时多一截。
func udQuietWindow() time.Duration { return time.Duration(sniffTimeout.Load()) + 200*time.Millisecond }

// 每种协议三格，客户端连发两轮同样的 QUIC Initial 到同一目标：
//   - 直连对照（「quic → 直连」）：目标收到两轮全部字节，用户计到的上行正好等于它，证明这条路真有流量、口径对；
//   - 嗅探后拦截（「quic + 这个目标端口 → 拦截」，要嗅探才判得出）：目标收 0，用户上下行都是 0；
//   - 超限（用户唯一的名额先被占掉）：目标收 0，上下行都是 0。
//
// 第二轮撞上第一轮留下的被拒状态（多目标的会话留着、单目标的会话已收尾），照样不计费。
func TestBlockedUDPNotBilled(t *testing.T) {
	// 嗅探超时调成 100ms（进程级设置，本用例不并行于别的顶层用例）：VMess XUDP 每个包都等满嗅探超时才发，
	// 静默期也按它定。两个 Initial 背靠背发出，100ms 内收得全，嗅探结论不变。
	prev := time.Duration(sniffTimeout.Load())
	SetSniffTimeout(100 * time.Millisecond)
	t.Cleanup(func() { SetSniffTimeout(prev) })
	initials := sniffQUICInitials(t, "www.example.com")
	var round int64
	for _, p := range initials {
		round += int64(len(p))
	}
	for i, proto := range udpFamilyProtos(M.Socksaddr{}) {
		t.Run(proto.name, func(t *testing.T) {
			t.Parallel()
			direct, blocked, quota := newUDSink(t), newUDSink(t), newUDSink(t)
			routing := &core.Routing{Routes: []core.Route{
				{Matcher: map[string]any{"app_protocol": "quic", "port": fmt.Sprint(blocked.addr().Port)}, OutboundTag: BlockTag, Audit: udBlockAudit},
				{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: DirectTag},
			}}
			users := make([]core.User, 3)
			for j := range users {
				id := 7700 + 10*i + j
				users[j] = core.User{ID: int64(id), UUID: fmt.Sprintf("7c2e5a10-3b4d-4e6f-8a9b-0c1d2e3f%04d", id)}
			}
			// 只有超限那一格的用户限 1 条：VMess XUDP 每个包各建一次上游，限了的话直连对照第二个包就超限。
			users[2].ConnLimit = 1
			c, inPort, tag := udStartCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, users)
			ledger := newUDLedger(c, tag)
			cells := []struct {
				name    string
				sink    *udSink
				user    core.User
				allowed bool
			}{
				{"直连对照", direct, users[0], true},
				{"嗅探后拦截", blocked, users[1], false},
				{"超限", quota, users[2], false},
			}
			for _, cell := range cells {
				t.Run(cell.name, func(t *testing.T) {
					t.Parallel()
					if cell.sink == quota {
						occupyQuota(t, c, tag, cell.user.ID)
					}
					target := cell.sink.addr()
					// 流式封装的协议在建会话时定目标：按这一格的目标取客户端。
					pc := udOpenFor(t, proto.name, target)(t, proto.inbound, inPort, cell.user)
					// 一个会话只有一个目标的协议（VLESS、VMess）目标被拦后整个会话收尾，第二轮写会报 broken pipe：
					// 那一轮服务端什么都没收到，同样不能计费，所以写错误只是不再往下写。
					send := func() {
						for _, p := range initials {
							if _, err := pc.WriteTo(p, target); err != nil {
								return
							}
						}
					}
					send()
					switch cell.sink {
					case direct:
						udWait(t, func() (bool, string) {
							got := cell.sink.received.Load()
							return got == round, fmt.Sprintf("第一轮目标收到 %d 字节，期望 %d", got, round)
						})
					case blocked:
						udWait(t, func() (bool, string) {
							_, _, hits := ledger.read(t, cell.user.ID)
							return hits > 0, "拦截规则一直没判（嗅探没定下来）"
						})
					}
					send()
					if cell.allowed {
						udWait(t, func() (bool, string) {
							got := cell.sink.received.Load()
							up, _, _ := ledger.read(t, cell.user.ID)
							return got == 2*round && up == got, fmt.Sprintf("目标收到 %d 字节（期望 %d），用户计上行 %d", got, 2*round, up)
						})
						return
					}
					deadline := time.Now().Add(udQuietWindow())
					for {
						up, down, _ := ledger.read(t, cell.user.ID)
						if got := cell.sink.received.Load(); got != 0 || up != 0 || down != 0 {
							t.Fatalf("被拒的会话：目标收到 %d 字节，用户计上行 %d、下行 %d（应一律 0）", got, up, down)
						}
						if time.Now().After(deadline) {
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				})
			}
		})
	}
}

// udOpenFor 取 proto 发往 IP 目标 target 的客户端。udpFamilyProtos 里流式封装的 Trojan、VLESS 按域名写目标，
// 这里改按 IP 写（目标是 IP 时数据面不解析，计费只看收发）；Juicity 的地址编码认得 IP 字面量，原样用。
func udOpenFor(t *testing.T, name string, target M.Socksaddr) func(t *testing.T, proto string, inPort int, user core.User) udpClient {
	t.Helper()
	switch name {
	case "trojan":
		return func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return udTrojanIPClient(t, inPort, user, target)
		}
	case "vless":
		return func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return udVLESSIPClient(t, inPort, user, target)
		}
	case "juicity":
		target = M.Socksaddr{Fqdn: target.Addr.String(), Port: target.Port}
	}
	for _, p := range udpFamilyProtos(target) {
		if p.name == name {
			return p.open
		}
	}
	t.Fatalf("没有协议 %q", name)
	return nil
}

// udTrojanIPClient 建一个发往 IP 目标 dest 的 Trojan UDP 会话。
func udTrojanIPClient(t *testing.T, port int, user core.User, dest M.Socksaddr) udpClient {
	t.Helper()
	conn := dialFamilyTCP(t, port)
	target := vlessDestination{IP: dest.Addr, Port: dest.Port}
	address, err := marshalTrojanAddress(target)
	if err != nil {
		t.Fatal(err)
	}
	header := append([]byte(trojanPasswordProof(user.UUID)+"\r\n"), trojanCommandUDP)
	header = append(append(header, address...), '\r', '\n')
	if _, err := conn.Write(header); err != nil {
		t.Fatal(err)
	}
	scratch := make([]byte, trojanUDPMaxPacket)
	return streamUDPClient{
		deadline: conn.SetReadDeadline,
		send:     func(p []byte) error { return writeTrojanUDPPacket(conn, target, p) },
		recv: func() ([]byte, error) {
			_, payload, err := readTrojanUDPPacket(conn, scratch)
			return payload, err
		},
	}
}

// udVLESSIPClient 建一个发往 IPv4 目标 dest 的 VLESS UDP 会话（地址类型 1）。
func udVLESSIPClient(t *testing.T, port int, user core.User, dest M.Socksaddr) udpClient {
	t.Helper()
	conn := dialFamilyTCP(t, port)
	id := uuid.MustParse(user.UUID)
	header := append([]byte{vlessVersion}, id[:]...)
	header = append(header, 0, vlessUDP, byte(dest.Port>>8), byte(dest.Port), 1)
	header = append(header, dest.Addr.AsSlice()...)
	if _, err := conn.Write(header); err != nil {
		t.Fatal(err)
	}
	return streamUDPClient{
		deadline: conn.SetReadDeadline,
		send:     func(p []byte) error { return writeVLESSUDPPacket(conn, p) },
		recv:     func() ([]byte, error) { return nil, fmt.Errorf("这里不收回包") },
	}
}

// udWait 等 cond 成立，最多 5 秒（只作兜底，正常几十毫秒内成立）。
func udWait(t *testing.T, cond func() (bool, string)) {
	t.Helper()
	if ok, why := waitFor(5*time.Second, cond); !ok {
		t.Fatal(why)
	}
}
