package kernel

// Native VLESS XUDP/mux framing.
//
// This is deliberately kept in the NativeCore package instead of delegating
// to a complete sing-box/xray runtime.  The wire format is the small mux
// envelope used by VLESS clients: a stream id, lifecycle status, network and
// optional address followed by a length-prefixed payload.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

const (
	vlessMuxStatusNew       byte = 1
	vlessMuxStatusKeep      byte = 2
	vlessMuxStatusEnd       byte = 3
	vlessMuxStatusKeepAlive byte = 4
	vlessMuxOptionData      byte = 1
	vlessMuxOptionError     byte = 2
	vlessMuxNetworkTCP      byte = 1
	vlessMuxNetworkUDP      byte = 2
)

type vlessMuxSession struct {
	adapter *vlessAdapter
	ctx     context.Context
	user    core.User
	// source 是外层连接的客户端地址，TCP 与 UDP 子流的路由元数据都带它（访问留证按它记来源）。
	source  netip.Addr
	writer  *bufio.Writer
	mu      sync.Mutex
	streams map[uint16]*vlessMuxStream
	wg      sync.WaitGroup
}

type vlessMuxStream struct {
	sessionID uint16
	network   byte
	dest      M.Socksaddr
	pipeW     *io.PipeWriter
	pipeR     *io.PipeReader
	// udp 只在 UDP 子流上有：整条子流共用的上行队列与按目标复用的上游 socket。
	udp *vlessMuxUDP
}

// vlessMuxUDPQueue 是一条 UDP 子流的上行队列长度。队列满了丢包（UDP 语义），
// 读循环不能被某个目标的建立（路由、出站握手）或限速卡住。
const vlessMuxUDPQueue = 128

type vlessMuxUDPPacket struct {
	dest    M.Socksaddr
	payload []byte
}

// vlessMuxUDP 是 XUDP 子流的上游侧：一个按目标复用上游 socket 的路由连接（与 sing-mux、
// AnyTLS 的 UoT 子流同一套，名额、限速、空闲回收都在里面），加一个按序写上游的 goroutine
// 和一个把回包写回客户端的 goroutine。旧实现每个上行包新建 socket、起 goroutine、分配 64KB、
// 只收一个回包：CPU 高，多回包的 UDP 丢包，只发不回的包每个占一个 socket 两秒。
type vlessMuxUDP struct {
	conn   *uotRoutedPacketConn
	up     chan vlessMuxUDPPacket
	cancel context.CancelFunc
}

func (u *vlessMuxUDP) close() {
	u.cancel()
	_ = u.conn.Close()
}

func (a *vlessAdapter) handleVLESSMux(ctx context.Context, conn net.Conn, user core.User, realitySession *RealitySession, remoteIPValue string) error {
	// 解不出时保持零值：与非 mux 路径同口径。
	source, _ := netip.ParseAddr(remoteIPValue)
	s := &vlessMuxSession{
		adapter: a, ctx: ctx, user: user, source: source,
		writer:  bufio.NewWriterSize(conn, 32<<10),
		streams: make(map[uint16]*vlessMuxStream),
	}
	// 子流绑在适配器级 ctx 上，不随这条连接结束；任何返回路径（含重复子流、不支持的网络或状态这类协议错误）都收掉子流并等转发协程退出
	defer func() {
		s.closeAll()
		s.wg.Wait()
	}()
	// The VLESS response header was emitted before entering this method. Keep
	// the mux writer independent so concurrent stream responses cannot intermix.
	reader := bufio.NewReaderSize(conn, 64<<10)
	for {
		streamID, status, option, network, destination, err := readVLESSMuxHeader(reader)
		if err != nil {
			s.closeAll()
			s.wg.Wait()
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return fmt.Errorf("vless mux header: %w", err)
		}
		s.mu.Lock()
		stream := s.streams[streamID]
		s.mu.Unlock()
		switch status {
		case vlessMuxStatusNew:
			if stream != nil {
				return fmt.Errorf("vless mux duplicate stream %d", streamID)
			}
			if network != vlessMuxNetworkTCP && network != vlessMuxNetworkUDP {
				return fmt.Errorf("vless mux network %d unsupported", network)
			}
			stream = s.newStream(streamID, network, destination, realitySession != nil)
		case vlessMuxStatusKeep:
			if stream == nil {
				_ = s.writeClose(streamID, true)
			}
		case vlessMuxStatusEnd:
			if stream != nil {
				s.removeStream(streamID, option&vlessMuxOptionError != 0)
			}
		case vlessMuxStatusKeepAlive:
		default:
			return fmt.Errorf("vless mux status %d unsupported", status)
		}
		if option&vlessMuxOptionData == 0 {
			continue
		}
		data, dataDestination, err := readVLESSMuxData(reader, destination)
		if err != nil {
			s.closeAll()
			s.wg.Wait()
			return fmt.Errorf("vless mux data: %w", err)
		}
		if stream == nil {
			continue
		}
		// TCP destinations are fixed by the NEW frame and are read by the
		// forwarding goroutine immediately; do not rewrite that field from the
		// receive loop. UDP streams may legitimately override it per packet.
		if stream.network == vlessMuxNetworkUDP && dataDestination.IsValid() {
			stream.dest = dataDestination
		}
		if stream.network == vlessMuxNetworkTCP {
			if _, err := stream.pipeW.Write(data); err != nil {
				s.removeStream(streamID, true)
			}
		} else {
			s.queueUDP(stream, stream.dest, data)
		}
	}
}

func (s *vlessMuxSession) newStream(id uint16, network byte, destination M.Socksaddr, reality bool) *vlessMuxStream {
	pipeR, pipeW := io.Pipe()
	stream := &vlessMuxStream{sessionID: id, network: network, dest: destination, pipeW: pipeW, pipeR: pipeR}
	s.mu.Lock()
	s.streams[id] = stream
	s.mu.Unlock()
	if network == vlessMuxNetworkTCP {
		s.wg.Add(1)
		goGuarded(nil, func() {
			defer s.wg.Done()
			s.forwardTCP(stream, reality)
		})
	} else {
		s.startUDP(stream)
	}
	return stream
}

// startUDP 给 UDP 子流建上游侧并起两个 goroutine；子流移除或外层断开时 close 一并收掉。
func (s *vlessMuxSession) startUDP(stream *vlessMuxStream) {
	a := s.adapter
	ctx, cancel := context.WithCancel(s.ctx)
	meta := route.Meta{Network: "udp", Protocol: "vless-mux", SourceIP: s.source, UserID: s.user.ID, ChainCode: s.user.ChainCode}
	remote := base.StringAddr(s.source.String())
	u := &vlessMuxUDP{
		up:     make(chan vlessMuxUDPPacket, vlessMuxUDPQueue),
		cancel: cancel,
		conn: newUOTRoutedPacketConn(ctx, a.plane, meta, uotUDPLimits{
			quota: &a.muxUDP, userID: s.user.ID, limiter: a.limiters.For(s.user),
			bill: func(n int64) { a.addTraffic(s.user, n, 0) },
			onDrop: func(err error) {
				if errors.Is(err, errUOTTargetLimit) {
					err = udpSessionLimitError("vless")
				}
				a.connErr.addr(StageSession, remote, err)
			},
		}),
	}
	stream.udp = u
	s.wg.Add(2)
	goGuarded(nil, func() {
		defer s.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-u.up:
				// 写不出去（名额用完、目标无效等）由路由连接丢包并经 onDrop 记录，这里只数写出去的。
				if n, _ := u.conn.WriteTo(p.payload, p.dest); n > 0 {
					a.addTraffic(s.user, int64(n), 0)
				}
			}
		}
	})
	goGuarded(nil, func() {
		defer s.wg.Done()
		for {
			packet, err := u.conn.next()
			if err != nil {
				return
			}
			if s.writePacketData(stream.sessionID, packet.payload, M.SocksaddrFromNet(packet.addr).Unwrap()) != nil {
				return
			}
			a.addTraffic(s.user, 0, int64(len(packet.payload)))
		}
	})
}

// queueUDP 把一个上行包交给子流的写 goroutine；队列满了就丢。
func (s *vlessMuxSession) queueUDP(stream *vlessMuxStream, dest M.Socksaddr, payload []byte) {
	if stream.udp == nil {
		return
	}
	select {
	case stream.udp.up <- vlessMuxUDPPacket{dest: dest, payload: payload}:
	default:
	}
}

func (s *vlessMuxSession) forwardTCP(stream *vlessMuxStream, reality bool) {
	if !stream.dest.IsValid() {
		_ = s.writeClose(stream.sessionID, true)
		s.removeStream(stream.sessionID, true)
		return
	}
	meta := route.Meta{Domain: stream.dest.Fqdn, IP: stream.dest.Addr, Port: stream.dest.Port, Network: "tcp", Protocol: "vless-mux", SourceIP: s.source, UserID: s.user.ID, ChainCode: s.user.ChainCode}
	if reality {
		meta.Protocol = "vless-reality-mux"
	}
	upstream, err := s.adapter.plane.DialTCP(s.ctx, meta, stream.dest)
	if err != nil {
		_ = s.writeClose(stream.sessionID, true)
		s.removeStream(stream.sessionID, true)
		return
	}
	defer upstream.Close()
	client := &vlessMuxTCPConn{stream: stream, session: s}
	relayMuxTCP(&s.adapter.sessions, s.user, core.RelayOptions{Limiter: s.adapter.limiters.For(s.user)},
		stream.pipeR, client, func() error { return s.writeClose(stream.sessionID, false) }, upstream)
	s.removeStream(stream.sessionID, false)
}

type vlessMuxTCPConn struct {
	stream  *vlessMuxStream
	session *vlessMuxSession
}

func (c *vlessMuxTCPConn) Write(p []byte) (int, error) {
	return c.session.writeData(c.stream.sessionID, p)
}

func (c *vlessMuxTCPConn) Close() error {
	return c.session.writeClose(c.stream.sessionID, false)
}

func (s *vlessMuxSession) writeData(id uint16, data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(data) > vlessUDPMaxPacket {
		data = data[:vlessUDPMaxPacket]
	}
	var frame [8]byte
	binary.BigEndian.PutUint16(frame[0:2], 4)
	binary.BigEndian.PutUint16(frame[2:4], id)
	frame[4], frame[5] = vlessMuxStatusKeep, vlessMuxOptionData
	binary.BigEndian.PutUint16(frame[6:8], uint16(len(data)))
	if _, err := s.writer.Write(frame[:]); err != nil {
		return 0, err
	}
	n, err := s.writer.Write(data)
	if err == nil {
		err = s.writer.Flush()
	}
	return n, err
}

func (s *vlessMuxSession) writePacketData(id uint16, data []byte, destination M.Socksaddr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var meta bytes.Buffer
	meta.WriteByte(vlessMuxNetworkUDP)
	if err := vmessAddressSerializer.WriteAddrPort(&meta, destination); err != nil {
		return err
	}
	var header [6]byte
	binary.BigEndian.PutUint16(header[0:2], uint16(meta.Len()+4))
	binary.BigEndian.PutUint16(header[2:4], id)
	header[4], header[5] = vlessMuxStatusKeep, vlessMuxOptionData
	if _, err := s.writer.Write(header[:]); err != nil {
		return err
	}
	if _, err := s.writer.Write(meta.Bytes()); err != nil {
		return err
	}
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(data)))
	if _, err := s.writer.Write(length[:]); err != nil {
		return err
	}
	if _, err := s.writer.Write(data); err != nil {
		return err
	}
	return s.writer.Flush()
}

func (s *vlessMuxSession) writeClose(id uint16, hasError bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var frame [6]byte
	binary.BigEndian.PutUint16(frame[0:2], 4)
	binary.BigEndian.PutUint16(frame[2:4], id)
	frame[4] = vlessMuxStatusEnd
	if hasError {
		frame[5] = vlessMuxOptionError
	}
	if _, err := s.writer.Write(frame[:]); err != nil {
		return err
	}
	return s.writer.Flush()
}

func (s *vlessMuxSession) removeStream(id uint16, withError bool) {
	s.mu.Lock()
	stream := s.streams[id]
	delete(s.streams, id)
	s.mu.Unlock()
	if stream != nil {
		if stream.udp != nil {
			stream.udp.close()
		}
		_ = stream.pipeW.CloseWithError(func() error {
			if withError {
				return io.ErrUnexpectedEOF
			}
			return nil
		}())
	}
}

func (s *vlessMuxSession) closeAll() {
	s.mu.Lock()
	streams := make([]*vlessMuxStream, 0, len(s.streams))
	for id, stream := range s.streams {
		delete(s.streams, id)
		streams = append(streams, stream)
	}
	s.mu.Unlock()
	for _, stream := range streams {
		if stream.udp != nil {
			stream.udp.close()
		}
		_ = stream.pipeW.Close()
	}
}

func readVLESSMuxHeader(reader io.Reader) (uint16, byte, byte, byte, M.Socksaddr, error) {
	var fixed [6]byte
	if _, err := io.ReadFull(reader, fixed[:]); err != nil {
		return 0, 0, 0, 0, M.Socksaddr{}, err
	}
	length := int(binary.BigEndian.Uint16(fixed[0:2]))
	if length < 4 || length > 4096 {
		return 0, 0, 0, 0, M.Socksaddr{}, fmt.Errorf("vless mux metadata length %d invalid", length)
	}
	meta := make([]byte, length-4)
	if _, err := io.ReadFull(reader, meta); err != nil {
		return 0, 0, 0, 0, M.Socksaddr{}, err
	}
	streamID := binary.BigEndian.Uint16(fixed[2:4])
	status, option := fixed[4], fixed[5]
	if len(meta) == 0 {
		return streamID, status, option, 0, M.Socksaddr{}, nil
	}
	network := meta[0]
	destination, err := vmessAddressSerializer.ReadAddrPort(bytes.NewReader(meta[1:]))
	if err != nil {
		return 0, 0, 0, 0, M.Socksaddr{}, fmt.Errorf("vless mux destination bytes %x: %w", meta, err)
	}
	return streamID, status, option, network, destination, nil
}

func readVLESSMuxData(reader io.Reader, destination M.Socksaddr) ([]byte, M.Socksaddr, error) {
	var length [2]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, M.Socksaddr{}, err
	}
	n := int(binary.BigEndian.Uint16(length[:]))
	data := make([]byte, n)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, M.Socksaddr{}, err
	}
	return data, destination, nil
}
