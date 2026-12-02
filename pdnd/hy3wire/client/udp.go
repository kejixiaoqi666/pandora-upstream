package hy3client

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/quicvarint"
)

// HY2 的 UDP 消息（一个 QUIC DATAGRAM 一条）：
//
//	会话号 u32 ‖ 包号 u16 ‖ 分片序号 u8 ‖ 分片数 u8 ‖ varint 地址长 ‖ 地址 ‖ 数据
const (
	udpHeaderFixed = 8
	maxAddrLength  = 2048
	// udpQueue 是每个会话收包队列的长度，满了丢（UDP 语义）。
	udpQueue = 256
	// defragSlots 是每个会话同时重组中的分片包上限。
	defragSlots = 8
)

// ErrUDPDisabled 表示服务端没开 UDP。
var ErrUDPDisabled = errors.New("hy3: UDP disabled by server")

// UDPPacket 是收到的一个代理 UDP 包。
type UDPPacket struct {
	Addr string
	Data []byte
}

// UDPSession 是一个代理 UDP 会话（对应服务端一个上游 socket）。多路径时会话属于
// 整个会话组，哪条连接都能收发。
type UDPSession struct {
	client   *Client
	id       uint32
	packetID uint16
	sendGate chan struct{}
	recv     chan UDPPacket
	done     chan struct{}
	once     sync.Once
	// dup 只在冗余多路径时有：服务端在每条连接上各发一份，去重。
	dup *hy3wire.DupFilter
	// fragMu 保护分片重组（多路径时几条连接的收包 goroutine 都会进来）。
	fragMu   sync.Mutex
	frags    [defragSlots]fragSlot
	nextSlot int
}

type fragSlot struct {
	used     bool
	packetID uint16
	got      int
	parts    [][]byte
	total    int
	expires  time.Time
}

// ListenUDP 开一个 UDP 会话。
func (c *Client) ListenUDP() (*UDPSession, error) {
	if !c.udpEnabled {
		return nil, ErrUDPDisabled
	}
	c.udpMu.Lock()
	defer c.udpMu.Unlock()
	select {
	case <-c.closed:
		return nil, net.ErrClosed
	default:
	}
	if len(c.udpByID) >= 1024 {
		return nil, errors.New("hy3: UDP session limit")
	}
	s := &UDPSession{client: c, id: c.udpNextID, recv: make(chan UDPPacket, udpQueue), done: make(chan struct{}), sendGate: make(chan struct{}, 1)}
	if c.redundant {
		s.dup = new(hy3wire.DupFilter)
	}
	c.udpNextID++
	c.udpByID[s.id] = s
	return s, nil
}

// WriteTo 把 data 发往 addr（host:port）；超过单个 DATAGRAM 的上限时分片。
func (s *UDPSession) WriteTo(data []byte, addr string) error {
	return s.WriteToContext(context.Background(), data, addr)
}

// WriteToContext 的上下文覆盖进入本地有界发送队列；已提交给 QUIC 的包不可撤回。
func (s *UDPSession) WriteToContext(ctx context.Context, data []byte, addr string) error {
	// 等同关联的前一次写完成时也允许取消。
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return net.ErrClosed
	case s.sendGate <- struct{}{}:
	}
	defer func() { <-s.sendGate }()
	select {
	case <-s.done:
		return net.ErrClosed
	case <-s.client.closed:
		return net.ErrClosed
	default:
	}
	if len(data) > 4096 {
		return errors.New("hy3: UDP payload exceeds 4096 bytes")
	}
	s.packetID++
	header := func(fragID, fragCount uint8) []byte {
		b := binary.BigEndian.AppendUint32(nil, s.id)
		b = binary.BigEndian.AppendUint16(b, s.packetID)
		b = append(b, fragID, fragCount)
		b = quicvarint.Append(b, uint64(len(addr)))
		return append(b, addr...)
	}
	limit := s.client.datagramSize()
	if len(header(0, 1))+len(data) <= limit {
		return s.client.sendDatagram(ctx, s.done, append(header(0, 1), data...))
	}
	chunk := limit - len(header(0, 1))
	if chunk <= 0 || (len(data)+chunk-1)/chunk > 255 {
		return &quic.DatagramTooLargeError{MaxDatagramPayloadSize: int64(limit)}
	}
	count := (len(data) + chunk - 1) / chunk
	for i := 0; i < count; i++ {
		part := data[i*chunk : min((i+1)*chunk, len(data))]
		if err := s.client.sendDatagram(ctx, s.done, append(header(uint8(i), uint8(count)), part...)); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrom 等下一个包。
func (s *UDPSession) ReadFrom(ctx context.Context) (UDPPacket, error) {
	select {
	case p := <-s.recv:
		return p, nil
	case <-s.done:
		return UDPPacket{}, net.ErrClosed
	case <-ctx.Done():
		return UDPPacket{}, ctx.Err()
	case <-s.client.closed:
		return UDPPacket{}, io.EOF
	}
}

// Close 关会话（只在本地注销；服务端靠空闲回收）。
func (s *UDPSession) Close() error {
	s.once.Do(func() {
		close(s.done)
		s.client.udpMu.Lock()
		delete(s.client.udpByID, s.id)
		s.client.udpMu.Unlock()
	})
	return nil
}

// datagramSize 是单条消息（含消息头）整包能发的上限：各条活着的连接里最小的
// （冗余模式下每条都要装得下），开了 FEC 的再扣 FEC 开销。
func (c *Client) datagramSize() int {
	size := 0
	for _, p := range c.livePaths() {
		s := p.limit.Size(p.conn)
		if p.fecEnc != nil {
			s -= hy3wire.FECOverhead
		}
		if size == 0 || s < size {
			size = s
		}
	}
	return max(size, 1)
}

// sendDatagram：冗余模式每条连接发一份；否则发第一条活着的，失败换下一条。
func (c *Client) sendDatagram(ctx context.Context, association <-chan struct{}, b []byte) error {
	err := net.ErrClosed
	for _, p := range c.livePaths() {
		sendErr := p.sender.Send(ctx, association, b)
		if sendErr == nil {
			err = nil
			if !c.redundant {
				return nil
			}
		} else if err != nil {
			err = sendErr
		}
	}
	return err
}

func (c *Client) receiveLoop(p *path) {
	for {
		b, err := p.conn.ReceiveDatagram(context.Background())
		if err != nil {
			return
		}
		if p.fecDec != nil {
			_ = p.fecDec.Feed(b, c.dispatch)
		} else {
			c.dispatch(b)
		}
	}
}

func (c *Client) dispatch(b []byte) {
	if len(b) < udpHeaderFixed {
		return
	}
	id := binary.BigEndian.Uint32(b[0:4])
	packetID := binary.BigEndian.Uint16(b[4:6])
	fragID, fragCount := b[6], b[7]
	if fragCount == 0 || fragID >= fragCount {
		return
	}
	addrLen, n, err := quicvarint.Parse(b[udpHeaderFixed:])
	if err != nil || addrLen > maxAddrLength || uint64(len(b)-udpHeaderFixed-n) < addrLen {
		return
	}
	rest := b[udpHeaderFixed+n:]
	addr, data := string(rest[:addrLen]), rest[addrLen:]
	if addrLen == 0 || len(data) > 4096 {
		return
	}
	c.udpMu.Lock()
	s := c.udpByID[id]
	c.udpMu.Unlock()
	if s == nil {
		return
	}
	if s.dup != nil && s.dup.Seen(packetID, fragID) {
		return
	}
	if fragCount > 1 {
		var ok bool
		if data, ok = s.defrag(packetID, fragID, fragCount, data); !ok {
			return
		}
	} else {
		data = append([]byte(nil), data...)
	}
	select {
	case s.recv <- UDPPacket{Addr: addr, Data: data}:
	default:
	}
}

func (s *UDPSession) defrag(packetID uint16, fragID, fragCount uint8, data []byte) ([]byte, bool) {
	if fragID >= fragCount {
		return nil, false
	}
	s.fragMu.Lock()
	defer s.fragMu.Unlock()
	var slot *fragSlot
	for i := range s.frags {
		if s.frags[i].used && time.Now().After(s.frags[i].expires) {
			s.frags[i] = fragSlot{}
		}
		if s.frags[i].used && s.frags[i].packetID == packetID {
			slot = &s.frags[i]
			break
		}
	}
	if slot == nil || len(slot.parts) != int(fragCount) {
		slot = &s.frags[s.nextSlot]
		s.nextSlot = (s.nextSlot + 1) % defragSlots
		*slot = fragSlot{used: true, packetID: packetID, parts: make([][]byte, fragCount), expires: time.Now().Add(5 * time.Second)}
	}
	if slot.parts[fragID] != nil {
		return nil, false
	}
	if slot.total+len(data) > 4096 {
		*slot = fragSlot{}
		return nil, false
	}
	slot.total += len(data)
	slot.parts[fragID] = append([]byte(nil), data...)
	slot.got++
	if slot.got != len(slot.parts) {
		return nil, false
	}
	var whole []byte
	for _, part := range slot.parts {
		if len(whole)+len(part) > 4096 {
			*slot = fragSlot{}
			return nil, false
		}
		whole = append(whole, part...)
	}
	*slot = fragSlot{}
	return whole, true
}
