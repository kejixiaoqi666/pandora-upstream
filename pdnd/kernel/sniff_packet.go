package kernel

import (
	"context"
	"net"

	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
)

// UDP 的按需嗅探：与 sniffConn 同一思路（见 sniff_conn.go 文件头），数据面在规则用得上时交给入站一个
// sniffPacketConn，先攒客户端发出的头几个包认 QUIC Initial 里的 SNI，再按结果选出站、建上游，
// 把攒的包按原目标原样发出去。第一个包不是 QUIC 就立即建上游（DNS、游戏等几乎不多等）；
// ClientHello 跨包时最多等嗅探超时。嗅探结果只用于选出站和访问留证，不改发包目标。

// sniffMaxPackets 是 UDP 嗅探最多攒的包数：ClientHello 再大也装得进几个 Initial，再多不是正常的首批。
const sniffMaxPackets = 8

type sniffPacket struct {
	b    []byte
	addr net.Addr
}

// sniffPacketConn 是 UDP 的嗅探包装。
type sniffPacketConn struct {
	sniffGate[net.PacketConn]
	meta route.Meta
	// listen 按补全后的 meta 选出站、建 UDP 上游（数据面传进来，访问留证也在里面记）。
	listen func(context.Context, route.Meta) (net.PacketConn, error)
	// 以下由 mu 保护，只在攒数据时用。
	sniffer sniff.QUICSniffer
	pending []sniffPacket
	size    int
	// routed 是建上游时用的（嗅探补全后的）meta，mu 保护，建上游前写好。
	routed route.Meta
}

func newSniffPacketConn(ctx context.Context, meta route.Meta, listen func(context.Context, route.Meta) (net.PacketConn, error)) *sniffPacketConn {
	c := &sniffPacketConn{meta: meta, listen: listen}
	c.start(ctx, c.onTimeout)
	return c
}

func (c *sniffPacketConn) onTimeout() {
	c.mu.Lock()
	if !c.claim() {
		c.mu.Unlock()
		return
	}
	r, pkts := c.sniffer.Result(), c.takePending()
	c.mu.Unlock()
	_ = c.connect(r, pkts)
}

// takePending 取走攒的包，调用方持有 mu。
func (c *sniffPacketConn) takePending() []sniffPacket {
	pkts := c.pending
	c.pending, c.size = nil, 0
	return pkts
}

// connect 按嗅探结果建上游，把攒的包按原目标发出去，记下结果。单包发送失败（目标不可达、私网拦截等）
// 不影响会话，与直接转发时一样只丢那个包。
func (c *sniffPacketConn) connect(r sniff.Result, pkts []sniffPacket) error {
	meta := sniffedMeta(c.meta, r)
	c.mu.Lock()
	c.routed = meta
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	up, err := c.listen(ctx, meta)
	cancel()
	if err == nil {
		for _, p := range pkts {
			_, _ = up.WriteTo(p.b, p.addr)
		}
	}
	return c.settle(up, err)
}

func (c *sniffPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	if c.state == sniffPending {
		c.pending = append(c.pending, sniffPacket{b: append([]byte(nil), p...), addr: addr})
		c.size += len(p)
		r, done := c.sniffer.Add(p)
		if !done && len(c.pending) < sniffMaxPackets && c.size < sniff.MaxBytes {
			c.mu.Unlock()
			return len(p), nil
		}
		c.claim()
		pkts := c.takePending()
		c.mu.Unlock()
		if err := c.connect(r, pkts); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	c.mu.Unlock()
	up, err := c.await(true)
	if err != nil {
		return 0, err
	}
	return up.WriteTo(p, addr)
}

// ReadFrom 等上游定下来再读；截止时间与 Close 立即打断（转发收尾靠设截止时间打断读）。
func (c *sniffPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	up, err := c.await(false)
	if err != nil {
		return 0, nil, err
	}
	return up.ReadFrom(p)
}

// routedMeta 返回建上游时用的 meta；上游还没定下来或没建成时 ok 为假。会话的逐包路由复查按它查会话的出站。
func (c *sniffPacketConn) routedMeta() (route.Meta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.routed, c.state == sniffSettled && c.err == nil
}

// settledUpstream 返回定下来的上游；还在嗅探时返回 nil（hy2 / TUIC 上行据此换成真上游的批量发送）。
func (c *sniffPacketConn) settledUpstream() net.PacketConn {
	if up, ok := c.settled(); ok {
		return up
	}
	return nil
}

func (c *sniffPacketConn) Close() error {
	return c.close(func() { c.pending, c.size = nil, 0 })
}

func (c *sniffPacketConn) LocalAddr() net.Addr {
	if up, ok := c.settled(); ok {
		return up.LocalAddr()
	}
	return &net.UDPAddr{}
}

var _ net.PacketConn = (*sniffPacketConn)(nil)
