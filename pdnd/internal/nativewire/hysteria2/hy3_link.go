package hysteria2

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/internal/nativewire/dgram"
	"github.com/sagernet/quic-go"
)

// HY3 的 fec 与 mp 在服务端的落点（Pandora 改动，上游没有）。
//
// UDP 会话不再直接对 *quic.Conn 发 DATAGRAM，而是经 datagramLink：
//   - connLink：一条连接的出口；协商了 fec 就经 FEC 发端（单包可用负载少 FECOverhead）；
//   - mpGroup：会话组的出口，按冗余 / 失效切换把 DATAGRAM 交给成员的 connLink。
//
// 没协商任何 HY3 能力时 connLink 直接转给 quic-go，与改前同一条路。

// datagramLink 是 UDP 会话发 DATAGRAM 的出口。
type datagramLink interface {
	SendDatagram(b []byte) error
	// datagramSize 是单条 HY2 消息（含消息头）整包能发的上限；refresh 为真时重新向
	// quic-go 问（发送遇到 DatagramTooLargeError，说明 PMTU 变小了）。
	datagramSize(refresh bool) int
}

type connLink struct {
	conn *quic.Conn
	// fec 非空时下行经 FEC 发端；认证时定下，之后不变。
	fec   *hy3wire.FECEncoder
	limit dgram.Limit
}

func (l *connLink) SendDatagram(b []byte) error {
	if l.fec != nil {
		return l.fec.Send(b)
	}
	return l.conn.SendDatagram(b)
}

func (l *connLink) datagramSize(refresh bool) int {
	var size int
	if refresh {
		size = l.limit.Refresh(l.conn)
	} else {
		size = l.limit.Size(l.conn)
	}
	if l.fec != nil {
		size -= hy3wire.FECOverhead
	}
	return max(size, 1)
}

// udpTable 是一组 UDP 会话（按会话号）：一条连接一份，会话组的成员共用组的那份。
type udpTable struct {
	access sync.RWMutex
	// closed 由 closeAll 在 access 内置位，此后不再建会话。
	closed bool
	conns  map[uint32]*udpPacketConn
}

func newUDPTable() *udpTable {
	return &udpTable{conns: make(map[uint32]*udpPacketConn)}
}

// closeAll 关掉表里全部会话。Close 里的 onDestroy 自己拿 access，这里先拷出再关。
func (t *udpTable) closeAll() {
	t.access.Lock()
	// 置标记与拷列表在同一把锁里：之后到的包（handleUDPMessage）不再插入。
	t.closed = true
	conns := make([]*udpPacketConn, 0, len(t.conns))
	for _, conn := range t.conns {
		conns = append(conns, conn)
	}
	t.access.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// mpGroup 是一个会话组：成员连接共用一张 UDP 会话表。
type mpGroup[U comparable] struct {
	token     string
	user      U
	redundant bool
	udp       *udpTable
	mu        sync.Mutex
	// members 按最近有上行排，第一个是失效切换模式下的下行出口。
	members []*serverSession[U]
}

var errMPNoMember = errors.New("hysteria2: multipath group has no live member")

func (g *mpGroup[U]) snapshot() []*serverSession[U] {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*serverSession[U](nil), g.members...)
}

// SendDatagram：冗余模式每个成员发一份，有一条成功就算成功；否则发给最近有上行的
// 成员，失败（连接已断）再试下一个。
func (g *mpGroup[U]) SendDatagram(b []byte) error {
	err := errMPNoMember
	for _, m := range g.snapshot() {
		if sendErr := m.link.SendDatagram(b); sendErr == nil {
			err = nil
			if !g.redundant {
				return nil
			}
		} else if err != nil {
			err = sendErr
		}
	}
	return err
}

// datagramSize 取成员里最小的：冗余模式下每个成员都要装得下。
func (g *mpGroup[U]) datagramSize(refresh bool) int {
	size := 0
	for _, m := range g.snapshot() {
		if s := m.link.datagramSize(refresh); size == 0 || s < size {
			size = s
		}
	}
	return max(size, 1)
}

// touch 把收到上行的成员挪到最前（失效切换模式的下行跟着上行走）。
func (g *mpGroup[U]) touch(s *serverSession[U]) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.members) > 1 && g.members[0] != s {
		for i, m := range g.members {
			if m == s {
				copy(g.members[1:i+1], g.members[:i])
				g.members[0] = s
				break
			}
		}
	}
}

// mpRegistry 是服务端的会话组表。
type mpRegistry[U comparable] struct {
	mu     sync.Mutex
	groups map[string]*mpGroup[U]
}

// join 把 s 并进令牌对应的组；令牌不认识、主人不同或组满了就新开一组。返回 s 所在的组。
func (r *mpRegistry[U]) join(s *serverSession[U], token string, redundant bool) (*mpGroup[U], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.groups == nil {
		r.groups = make(map[string]*mpGroup[U])
	}
	if g := r.groups[token]; token != "" && g != nil && g.user == s.authUser {
		g.mu.Lock()
		if len(g.members) < hy3wire.MPMaxMembers {
			g.members = append([]*serverSession[U]{s}, g.members...)
			g.mu.Unlock()
			return g, nil
		}
		g.mu.Unlock()
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	g := &mpGroup[U]{
		token: base64.RawURLEncoding.EncodeToString(raw[:]), user: s.authUser, redundant: redundant,
		udp: newUDPTable(), members: []*serverSession[U]{s},
	}
	r.groups[g.token] = g
	return g, nil
}

// leave 把 s 从组里摘掉；组空了就从表里删掉，返回 true（调用方收尾 UDP 会话）。
func (r *mpRegistry[U]) leave(g *mpGroup[U], s *serverSession[U]) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, m := range g.members {
		if m == s {
			g.members = append(g.members[:i], g.members[i+1:]...)
			break
		}
	}
	if len(g.members) > 0 {
		return false
	}
	if r.groups[g.token] == g {
		delete(r.groups, g.token)
	}
	return true
}
