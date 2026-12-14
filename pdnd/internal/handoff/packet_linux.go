package handoff

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
)

// 读仍由协议自己的读循环驱动，必须同时接管 quic-go 的批量读。
type packet struct {
	owner    *socket
	conn     *net.UDPConn
	batch    *ipv4.PacketConn
	read     sync.Mutex
	buf      []byte
	mu       sync.Mutex
	in       net.Conn
	out      *os.File
	flows    *packetFlows
	deadline time.Time
	changed  chan struct{}
}

type packetFlows struct {
	sync.Mutex
	quic  *cidOwner
	seen  map[netip.AddrPort]time.Time
	sweep time.Time
}

func (p *packet) setOwner(o *cidOwner) {
	f := p.flows
	f.Lock()
	defer f.Unlock()
	f.quic = o
	f.seen = nil
}

func newPacket(s *socket, c *net.UDPConn, in net.Conn) *packet {
	return &packet{owner: s, conn: c, in: in, flows: &packetFlows{seen: make(map[netip.AddrPort]time.Time)}, changed: make(chan struct{})}
}

// GroupPacketFlows 在开始读包前调用。同一入站只换目的端口时仍属旧来源；
// 明文 QUIC 共用 CID 归属，其余协议共用来源表，不能按 IP 合并不同用户。
func GroupPacketFlows(conns []net.PacketConn) {
	registry.Lock()
	defer registry.Unlock()
	var flows *packetFlows
	for _, conn := range conns {
		if p, ok := conn.(*packet); ok {
			if flows == nil {
				flows = p.flows
			}
			p.flows = flows
		}
	}
}
func (p *packet) LocalAddr() net.Addr                       { return p.conn.LocalAddr() }
func (p *packet) Close() error                              { return p.owner.Close() }
func (p *packet) WriteTo(b []byte, a net.Addr) (int, error) { return p.conn.WriteTo(b, a) }
func (p *packet) WriteToUDPAddrPort(b []byte, a netip.AddrPort) (int, error) {
	return p.conn.WriteToUDPAddrPort(b, a)
}
func (p *packet) SetReadBuffer(n int) error          { return p.conn.SetReadBuffer(n) }
func (p *packet) SetWriteBuffer(n int) error         { return p.conn.SetWriteBuffer(n) }
func (p *packet) SetWriteDeadline(t time.Time) error { return p.conn.SetWriteDeadline(t) }
func (p *packet) SetDeadline(t time.Time) error {
	return errors.Join(p.SetReadDeadline(t), p.SetWriteDeadline(t))
}
func (p *packet) SetReadDeadline(t time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadline = t
	if p.changed != nil {
		close(p.changed)
		p.changed = make(chan struct{})
	}
	if p.in != nil {
		if err := p.in.SetReadDeadline(t); err != nil {
			return err
		}
	}
	return p.conn.SetReadDeadline(t)
}
func (p *packet) wait() error {
	for p.owner.gate != nil {
		select {
		case <-p.owner.gate:
			return nil
		default:
		}
		p.mu.Lock()
		d, changed := p.deadline, p.changed
		p.mu.Unlock()
		var timeout <-chan time.Time
		if !d.IsZero() {
			timeout = time.After(time.Until(d))
		}
		select {
		case <-p.owner.done:
			return net.ErrClosed
		case <-p.owner.gate:
			return nil
		case <-changed:
		case <-timeout:
			return os.ErrDeadlineExceeded
		}
	}
	return nil
}
func (p *packet) direct() bool         { p.mu.Lock(); defer p.mu.Unlock(); return p.in == nil }
func (p *packet) forward(out *os.File) { p.mu.Lock(); defer p.mu.Unlock(); p.out = out }
func (p *packet) stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.conn.Close()
	if p.in != nil {
		err = errors.Join(err, p.in.Close())
	}
	if p.out != nil {
		err = errors.Join(err, p.out.Close())
	}
	return err
}
func (p *packet) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := p.ReadFromUDPAddrPort(b)
	if err != nil {
		return 0, nil, err
	}
	return n, net.UDPAddrFromAddrPort(a), nil
}

// 切流后只续期旧地址；按监听组分表，限制未认证来源占用的内存。
const idle = 10 * time.Minute

func (p *packet) route(a netip.AddrPort, b []byte) *os.File {
	f := p.flows
	f.Lock()
	defer f.Unlock()
	if f.quic != nil {
		if p.out != nil && !f.quic.owns(b) {
			return p.out
		}
		return nil
	}
	a = netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
	now := time.Now()
	last, ok := f.seen[a]
	if p.out != nil && (!ok || now.Sub(last) > idle) {
		return p.out
	}
	if now.After(f.sweep) {
		for k, v := range f.seen {
			if now.Sub(v) > idle {
				delete(f.seen, k)
			}
		}
		f.sweep = now.Add(time.Minute)
	}
	if ok || len(f.seen) < 65536 {
		f.seen[a] = now
	}
	return nil
}

func (p *packet) SyscallConn() (syscall.RawConn, error) { return p.conn.SyscallConn() }
func (p *packet) WriteMsgUDP(b, oob []byte, a *net.UDPAddr) (int, int, error) {
	return p.conn.WriteMsgUDP(b, oob, a)
}
func (p *packet) ReadMsgUDP(b, oob []byte) (int, int, int, *net.UDPAddr, error) {
	ms := []ipv4.Message{{Buffers: [][]byte{b}, OOB: oob}}
	if _, err := p.ReadBatch(ms, 0); err != nil {
		return 0, 0, 0, nil, err
	}
	m := ms[0]
	return m.N, m.NN, m.Flags, m.Addr.(*net.UDPAddr), nil
}

// QUIC 按下标另存缓冲的所有权。过滤后只能复制内容，不能交换消息的缓冲。
func (p *packet) ReadBatch(ms []ipv4.Message, flags int) (int, error) {
	p.read.Lock()
	defer p.read.Unlock()
	if err := p.wait(); err != nil {
		return 0, err
	}
	if len(ms) == 0 {
		return 0, nil
	}
	if !p.direct() {
		n, a, nn, f, err := p.receive(ms[0].Buffers[0], ms[0].OOB)
		if err != nil {
			return 0, err
		}
		if a.IsValid() {
			ms[0].N = n
			ms[0].NN = nn
			ms[0].Flags = f
			ms[0].Addr = net.UDPAddrFromAddrPort(a)
			return 1, nil
		}
	}
	if p.batch == nil {
		p.batch = ipv4.NewPacketConn(p.conn)
	}
	for {
		n, err := p.batch.ReadBatch(ms, flags)
		if err != nil || n == 0 {
			return n, err
		}
		keep := 0
		for i := range n {
			m := &ms[i]
			a := m.Addr.(*net.UDPAddr).AddrPort()
			data := m.Buffers[0][:min(m.N, len(m.Buffers[0]))]
			if out := p.route(a, data); out != nil {
				p.send(out, a, data, m.OOB[:m.NN], m.Flags)
				continue
			}
			if keep != i {
				dst := &ms[keep]
				dst.N = copy(dst.Buffers[0], data)
				dst.NN = copy(dst.OOB, m.OOB[:m.NN])
				dst.Flags, dst.Addr = m.Flags, m.Addr
			}
			keep++
		}
		if keep > 0 {
			return keep, nil
		}
	}
}

func (p *packet) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	p.read.Lock()
	defer p.read.Unlock()
	var zero netip.AddrPort
	if err := p.wait(); err != nil {
		return 0, zero, err
	}
	if !p.direct() {
		n, a, _, _, err := p.receive(b, nil)
		if err != nil || a.IsValid() {
			return n, a, err
		}
	}
	for {
		n, a, err := p.conn.ReadFromUDPAddrPort(b)
		if err != nil {
			return n, a, err
		}
		out := p.route(a, b[:n])
		if out == nil {
			return n, a, nil
		}
		p.send(out, a, b[:n], nil, 0)
	}
}

// 只有持有 read 锁的读者才会清除 in；EOF 后切换到继承的 UDP socket。
func (p *packet) receive(b, oob []byte) (int, netip.AddrPort, int, int, error) {
	var zero netip.AddrPort
	in := p.in
	if p.buf == nil {
		p.buf = make([]byte, 65536+512)
	}
	n, err := in.Read(p.buf)
	if errors.Is(err, io.EOF) {
		p.mu.Lock()
		p.in = nil
		_ = in.Close()
		p.mu.Unlock()
		p.buf = nil
		return 0, zero, 0, 0, nil
	}
	if err != nil {
		return 0, zero, 0, 0, err
	}
	off := 3 + int(p.buf[0])
	start := off + int(p.buf[1])
	var a netip.AddrPort
	if n < start || a.UnmarshalBinary(p.buf[3:off]) != nil {
		return 0, zero, 0, 0, errors.New("handoff: 无效转发包")
	}
	p.route(a, p.buf[start:n])
	return copy(b, p.buf[start:n]), a, copy(oob, p.buf[off:start]), int(p.buf[2]), nil
}

// 地址长度、OOB 长度、消息标志，后接 AddrPort（含 IPv6 zone）、OOB、负载。
func (p *packet) send(out *os.File, a netip.AddrPort, b, oob []byte, flags int) {
	header, _ := a.AppendBinary(make([]byte, 3, 48))
	if len(oob) > 255 || len(header)-3 > 255 {
		return
	}
	header[0], header[1], header[2] = byte(len(header)-3), byte(len(oob)), byte(flags)
	// 子进程卡住时和 UDP 一样丢包，不堵住旧会话。与 stop 共用锁保护 fd 生命周期。
	p.mu.Lock()
	_, _ = unix.SendmsgBuffers(int(out.Fd()), [][]byte{header, oob, b}, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
	p.mu.Unlock()
}
