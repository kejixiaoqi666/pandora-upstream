package hy3wire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// TCP 回落（能力名 tcp-fallback）：UDP 被封或严重限速时，同一个端口的 TCP 上先做
// TLS 1.3（与 QUIC 同一张证书，外面看是普通 HTTPS），然后客户端发 TCPPreface，
// 之后两个方向都是「长度 u16 ‖ QUIC 包」一帧接一帧。服务端把这些包交给同一个 QUIC
// 服务端：认证、TCP、UDP、限速、计量全部照旧。
//
// 前言不对（浏览器、扫描器）按普通 HTTPS 站点回 404 再关。
//
// QUIC 跑在 TCP 上有两层拥塞控制与队头阻塞，只是保底通路，不追求性能。
const (
	// TCPPreface 是 TLS 之后客户端发的前 8 个字节。
	TCPPreface = "HY3TCP/1"
	// TCPFrameMax 是一帧的上限（够装任何 QUIC 包）。
	TCPFrameMax = 1 << 14
	// TCPIdleTimeout：服务端这么久没往一条回落连接回过 QUIC 包就关它（QUIC 自己有保活，10 秒一次，
	// 服务端回 ACK）。看的是回包、不是收包：这一层解不开 QUIC，分不出收到的是合法的包还是垃圾；
	// QUIC 服务端只给它认得的包（握手、已建连接上的包）回包，垃圾、空帧都不回，也就不续期。
	TCPIdleTimeout = 90 * time.Second
)

var errFrameTooLarge = errors.New("hy3 tcp: frame too large")

func readFrame(r *bufio.Reader, p []byte) (int, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, err
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	if n > TCPFrameMax {
		return 0, errFrameTooLarge
	}
	if n > len(p) {
		// 对端发了比接收缓冲大的包：读掉丢弃（quic-go 的缓冲按最大包长给，正常不会有）。
		_, err := r.Discard(n)
		return 0, err
	}
	_, err := io.ReadFull(r, p[:n])
	return n, err
}

// StreamPacketConn 把一条（已经过 TLS 与前言的）流连接包成 net.PacketConn，给客户端
// 的 QUIC 用：对端只有一个，地址就是流的对端地址。
type StreamPacketConn struct {
	conn   net.Conn
	reader *bufio.Reader
	writer *frameWriter
}

// NewStreamPacketConn 包装 conn。调用方先发好 TCPPreface。
func NewStreamPacketConn(conn net.Conn) *StreamPacketConn {
	return &StreamPacketConn{conn: conn, reader: bufio.NewReaderSize(conn, 64<<10), writer: newFrameWriter(conn)}
}

func (c *StreamPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, err := readFrame(c.reader, p)
		if err != nil {
			return 0, nil, err
		}
		if n > 0 {
			return n, c.conn.RemoteAddr(), nil
		}
	}
}

func (c *StreamPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	if err := c.writer.write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *StreamPacketConn) Close() error {
	c.writer.close()
	return c.conn.Close()
}
func (c *StreamPacketConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *StreamPacketConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *StreamPacketConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *StreamPacketConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

// TCPPacketMux 是服务端：把多条回落流连接汇成一个 net.PacketConn 交给 QUIC 监听。
// 每条流连接的对端地址就是它在 QUIC 眼里的地址（TCP 的对端地址各不相同）。
type TCPPacketMux struct {
	local   net.Addr
	packets chan muxPacket
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	conns   map[string]*muxConn
	pool    sync.Pool
	idle    time.Duration // 空闲期限，即 TCPIdleTimeout（测试可改短）
}

type muxConn struct {
	conn   net.Conn
	writer *frameWriter
	// renewed 是上次续空闲期限的时刻（UnixNano）；回包时隔一阵才续一次，免得每个包都改一次期限。
	renewed atomic.Int64
}

// renew 在服务端往这条连接回包后续空闲期限，距上次续期不到 idle/8 时跳过。
func (mc *muxConn) renew(idle time.Duration) {
	now := time.Now()
	if last := mc.renewed.Load(); now.UnixNano()-last < int64(idle/8) || !mc.renewed.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	_ = mc.conn.SetReadDeadline(now.Add(idle))
}

type muxPacket struct {
	buf  *[]byte
	n    int
	addr net.Addr
}

// NewTCPPacketMux 建一个汇聚连接；local 是 LocalAddr 报的地址（监听地址）。
func NewTCPPacketMux(local net.Addr) *TCPPacketMux {
	m := &TCPPacketMux{local: local, packets: make(chan muxPacket, 256), done: make(chan struct{}), conns: make(map[string]*muxConn), idle: TCPIdleTimeout}
	m.pool.New = func() any {
		b := make([]byte, TCPFrameMax)
		return &b
	}
	return m
}

// Serve 收一条已经读过前言的流连接，读到出错（对端关、空闲超时、坏帧）为止，然后
// 关掉它。reader 是读前言时用的那个（里面可能已经缓冲了后面的帧）。阻塞调用。
func (m *TCPPacketMux) Serve(conn net.Conn, reader *bufio.Reader) {
	key := conn.RemoteAddr().String()
	mc := &muxConn{conn: conn, writer: newFrameWriter(conn)}
	m.mu.Lock()
	m.conns[key] = mc
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.conns[key] == mc {
			delete(m.conns, key)
		}
		m.mu.Unlock()
		mc.writer.close()
		_ = conn.Close()
	}()
	// 收到的帧一概不续空闲期限（见 TCPIdleTimeout）：只有服务端回包（WriteTo）才续，
	// 否则只发空帧或垃圾就能把连接一直挂着。
	mc.renewed.Store(time.Now().UnixNano())
	_ = conn.SetReadDeadline(time.Now().Add(m.idle))
	for {
		buf := m.pool.Get().(*[]byte)
		n, err := readFrame(reader, *buf)
		if err != nil {
			m.pool.Put(buf)
			return
		}
		if n == 0 {
			m.pool.Put(buf)
			continue
		}
		select {
		case m.packets <- muxPacket{buf: buf, n: n, addr: conn.RemoteAddr()}:
		case <-m.done:
			m.pool.Put(buf)
			return
		}
	}
}

func (m *TCPPacketMux) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case pkt := <-m.packets:
		n := copy(p, (*pkt.buf)[:pkt.n])
		m.pool.Put(pkt.buf)
		return n, pkt.addr, nil
	case <-m.done:
		return 0, nil, net.ErrClosed
	}
}

func (m *TCPPacketMux) WriteTo(p []byte, addr net.Addr) (int, error) {
	m.mu.Lock()
	mc := m.conns[addr.String()]
	m.mu.Unlock()
	if mc == nil {
		// 流连接已经断了：当成丢包（QUIC 自己会处理）。
		return len(p), nil
	}
	if err := mc.writer.write(p); err != nil {
		_ = mc.conn.Close()
		return len(p), nil
	}
	mc.renew(m.idle)
	return len(p), nil
}

// Close 停止收包并关掉全部流连接。
func (m *TCPPacketMux) Close() error {
	m.once.Do(func() {
		close(m.done)
		m.mu.Lock()
		for _, mc := range m.conns {
			mc.writer.close()
			_ = mc.conn.Close()
		}
		m.mu.Unlock()
	})
	return nil
}

func (m *TCPPacketMux) LocalAddr() net.Addr              { return m.local }
func (m *TCPPacketMux) SetDeadline(time.Time) error      { return nil }
func (m *TCPPacketMux) SetReadDeadline(time.Time) error  { return nil }
func (m *TCPPacketMux) SetWriteDeadline(time.Time) error { return nil }
