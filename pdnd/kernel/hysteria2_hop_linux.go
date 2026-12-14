//go:build linux

package kernel

import (
	"errors"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/internal/handoff"
	"golang.org/x/net/ipv4"
)

// 跳跃入站的批量聚合连接（Linux）。
//
// quic-go 只有在连接实现 OOBCapablePacketConn 加 ReadBatch 时才走 recvmmsg 批量收、
// GSO 合包发、ECN 与 packet-info；逐包的 hysteria2HopPacketConn 只是 net.PacketConn，
// 开跳跃的入站因此全部退回逐包。这里：
//
//   - 每个 socket 一个 recvmmsg 读循环，包连同来源、Flags、OOB 进有界队列；
//     ReadBatch 至少等一包，再不等待地凑满调用方的槽位；
//   - 回包选路与逐包实现相同（客户端地址 → 最近收包端口，未知走主端口），只在包交给
//     QUIC 时更新；WriteMsgUDP 整条消息（含 GSO 的 UDP_SEGMENT、ECN、源地址）原样
//     交给选中的 socket；
//   - SyscallConn 的 Control 对每个 socket 执行：quic-go 对代表 fd 做的设置（ECN 接收、
//     DF、packet-info、收发缓冲）因此落到全部端口。它的探测（GSO、缓冲大小）取最后
//     一个 fd 的结果；同一入站的 socket 地址族、内核相同，结果一致。

const (
	hopReadBatchSize = 8    // 与 quic-go Linux 的 batchSize 相同
	hopPacketBufSize = 2048 // 大于 quic-go 的 MaxPacketBufferSize（1452）加混淆盐；更大的包标 MSG_TRUNC
	hopOOBSize       = 128  // 与 quic-go 的 oobBufferSize 相同
)

// 内存上界：每个 socket 读循环常驻 hopReadBatchSize 个包（约 17KB，65 个 socket 约 1.1MB），
// 队列满时再多 hopPacketChanCap 个（约 4.4MB）。

var errHopRawIO = errors.New("hysteria2 跳跃入站不支持直接读写 fd，请走聚合连接的收发方法")

type hopSocket interface {
	net.PacketConn
	syscall.Conn
	SetReadBuffer(int) error
	SetWriteBuffer(int) error
	WriteMsgUDP([]byte, []byte, *net.UDPAddr) (int, int, error)
	ReadBatch([]ipv4.Message, int) (int, error)
}

type hopUDP struct {
	*net.UDPConn
	batch *ipv4.PacketConn
}

func (u *hopUDP) ReadBatch(ms []ipv4.Message, flags int) (int, error) {
	return u.batch.ReadBatch(ms, flags)
}

type hopBatchPacket struct {
	buf   [hopPacketBufSize]byte
	oob   [hopOOBSize]byte
	n     int
	oobn  int
	flags int
	addr  *net.UDPAddr
	conn  hopSocket
}

var hopBatchPacketPool = sync.Pool{New: func() any { return new(hopBatchPacket) }}

type hysteria2HopBatchConn struct {
	conns     []hopSocket // conns[0] 是主端口
	readCh    chan *hopBatchPacket
	done      chan struct{}
	closeOnce sync.Once
	deadline  hopReadDeadline
	routes    hopRoutes[netip.AddrPort, hopSocket]
}

// QUICPrimary 供 handoff 设置整个跳跃组共享的 CID 归属。
func (c *hysteria2HopBatchConn) QUICPrimary() net.PacketConn { return c.conns[0] }

// newHysteria2HopPacketConn 聚合主端口与跳跃端口：全是 UDP socket 时用批量实现，否则逐包。
func newHysteria2HopPacketConn(mainConn net.PacketConn, extraConns []net.PacketConn) net.PacketConn {
	ports := append([]net.PacketConn{mainConn}, extraConns...)
	handoff.GroupPacketFlows(ports)
	conns := make([]hopSocket, 0, len(ports))
	for _, pc := range ports {
		switch s := pc.(type) {
		case hopSocket:
			// 必须由交接包装器读包；从 SyscallConn 重建批量读会绕过分流。
			conns = append(conns, s)
		case *net.UDPConn:
			conns = append(conns, &hopUDP{s, ipv4.NewPacketConn(s)})
		default:
			return newHysteria2HopGenericConn(mainConn, extraConns)
		}
	}
	c := &hysteria2HopBatchConn{
		conns:    conns,
		readCh:   make(chan *hopBatchPacket, hopPacketChanCap),
		done:     make(chan struct{}),
		deadline: newHopReadDeadline(),
	}
	for _, conn := range conns {
		go c.readLoop(conn)
	}
	return c
}

func (c *hysteria2HopBatchConn) readLoop(conn hopSocket) {
	var pkts [hopReadBatchSize]*hopBatchPacket
	ms := make([]ipv4.Message, hopReadBatchSize)
	for i := range ms {
		pkts[i] = hopBatchPacketPool.Get().(*hopBatchPacket)
		ms[i].Buffers = [][]byte{pkts[i].buf[:]}
		ms[i].OOB = pkts[i].oob[:]
	}
	defer func() {
		for _, p := range pkts {
			hopBatchPacketPool.Put(p)
		}
	}()
	for {
		n, err := conn.ReadBatch(ms, 0)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-c.done:
				return
			default:
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		for i := range n {
			addr, ok := ms[i].Addr.(*net.UDPAddr)
			if !ok {
				continue
			}
			p := pkts[i]
			p.n, p.oobn, p.flags, p.addr, p.conn = ms[i].N, ms[i].NN, ms[i].Flags, addr, conn
			select {
			case c.readCh <- p:
			case <-c.done:
				return
			}
			// 包的所有权已交给队列，这个槽位换一个新包。
			pkts[i] = hopBatchPacketPool.Get().(*hopBatchPacket)
			ms[i].Buffers[0] = pkts[i].buf[:]
			ms[i].OOB = pkts[i].oob[:]
		}
	}
}

func hopRouteKey(addr *net.UDPAddr) netip.AddrPort {
	ap := addr.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// deliver 把包拷进调用方的消息并归还包；记下回包路由。
func (c *hysteria2HopBatchConn) deliver(m *ipv4.Message, p *hopBatchPacket) {
	m.N, m.NN, m.Flags, m.Addr = 0, 0, p.flags, p.addr
	if len(m.Buffers) > 0 {
		m.N = copy(m.Buffers[0], p.buf[:p.n])
	}
	if m.N < p.n {
		m.Flags |= syscall.MSG_TRUNC
	}
	// 控制信息不截半条：放不下就整段不给并标 MSG_CTRUNC（quic-go 解析残缺的会报错）。
	if p.oobn <= len(m.OOB) {
		m.NN = copy(m.OOB, p.oob[:p.oobn])
	} else {
		m.Flags |= syscall.MSG_CTRUNC
	}
	c.routes.remember(hopRouteKey(p.addr), p.conn)
	p.addr, p.conn = nil, nil
	hopBatchPacketPool.Put(p)
}

func (c *hysteria2HopBatchConn) ReadBatch(ms []ipv4.Message, _ int) (int, error) {
	if len(ms) == 0 {
		return 0, nil
	}
	p, err := hopReceive(&c.deadline, c.readCh, c.done)
	if err != nil {
		return 0, err
	}
	c.deliver(&ms[0], p)
	for n := 1; n < len(ms); n++ {
		select {
		case p := <-c.readCh:
			c.deliver(&ms[n], p)
		default:
			return n, nil
		}
	}
	return len(ms), nil
}

func (c *hysteria2HopBatchConn) ReadMsgUDP(b, oob []byte) (n, oobn, flags int, addr *net.UDPAddr, err error) {
	p, err := hopReceive(&c.deadline, c.readCh, c.done)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	m := ipv4.Message{Buffers: [][]byte{b}, OOB: oob}
	addr = p.addr
	c.deliver(&m, p)
	return m.N, m.NN, m.Flags, addr, nil
}

func (c *hysteria2HopBatchConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, _, _, addr, err := c.ReadMsgUDP(b, nil)
	if err != nil {
		return 0, nil, err
	}
	return n, addr, nil
}

func (c *hysteria2HopBatchConn) route(addr *net.UDPAddr) hopSocket {
	if addr != nil {
		if conn, ok := c.routes.lookup(hopRouteKey(addr)); ok {
			return conn
		}
	}
	return c.conns[0]
}

func (c *hysteria2HopBatchConn) WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (int, int, error) {
	return c.route(addr).WriteMsgUDP(b, oob, addr)
}

func (c *hysteria2HopBatchConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	udpAddr, ok := addr.(*net.UDPAddr)
	if !ok {
		return c.conns[0].WriteTo(b, addr)
	}
	return c.route(udpAddr).WriteTo(b, udpAddr)
}

func (c *hysteria2HopBatchConn) SyscallConn() (syscall.RawConn, error) {
	return hopRawConn(c.conns), nil
}

// eachConn 对每个 socket 执行 f，返回第一个错误。
func (c *hysteria2HopBatchConn) eachConn(f func(hopSocket) error) error {
	var firstErr error
	for _, conn := range c.conns {
		if err := f(conn); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *hysteria2HopBatchConn) SetReadBuffer(bytes int) error {
	return c.eachConn(func(conn hopSocket) error { return conn.SetReadBuffer(bytes) })
}

func (c *hysteria2HopBatchConn) SetWriteBuffer(bytes int) error {
	return c.eachConn(func(conn hopSocket) error { return conn.SetWriteBuffer(bytes) })
}

func (c *hysteria2HopBatchConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		err = c.eachConn(func(conn hopSocket) error { return conn.Close() })
	})
	return err
}

func (c *hysteria2HopBatchConn) LocalAddr() net.Addr { return c.conns[0].LocalAddr() }

func (c *hysteria2HopBatchConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

func (c *hysteria2HopBatchConn) SetReadDeadline(t time.Time) error {
	c.deadline.set(t)
	return nil
}

func (c *hysteria2HopBatchConn) SetWriteDeadline(t time.Time) error {
	return c.eachConn(func(conn hopSocket) error { return conn.SetWriteDeadline(t) })
}

// hopRawConn 只开放 Control（对每个 socket 执行）；直接读写 fd 会绕过聚合与选路，一律报错。
type hopRawConn []hopSocket

func (r hopRawConn) Control(f func(fd uintptr)) error {
	for _, conn := range r {
		raw, err := conn.SyscallConn()
		if err != nil {
			return err
		}
		if err := raw.Control(f); err != nil {
			return err
		}
	}
	return nil
}

func (hopRawConn) Read(func(fd uintptr) bool) error  { return errHopRawIO }
func (hopRawConn) Write(func(fd uintptr) bool) error { return errHopRawIO }
