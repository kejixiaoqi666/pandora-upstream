package kernel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

const (
	vmessMuxStatusNew       byte = 1
	vmessMuxStatusKeep      byte = 2
	vmessMuxStatusEnd       byte = 3
	vmessMuxStatusKeepAlive byte = 4
	vmessMuxOptionData      byte = 1
	vmessMuxOptionError     byte = 2
	vmessMuxNetworkTCP      byte = 1
	vmessMuxNetworkUDP      byte = 2
)

type vmessMuxSession struct {
	adapter *vmessAdapter
	ctx     context.Context
	user    core.User
	// source 是外层连接的客户端地址，TCP 与 UDP 子流的路由元数据都带它（访问留证按它记来源）。
	source  netip.Addr
	writer  io.Writer
	mu      sync.Mutex
	streams map[uint16]*vmessMuxStream
	wg      sync.WaitGroup
}

type vmessMuxStream struct {
	sessionID uint16
	network   byte
	// dest 是建流时的目的地址，建好后只读（TCP 转发协程读它）。
	dest M.Socksaddr
	// udpDest 是 UDP 流当前的目的地址，只在 handleMux 主循环里读写。
	udpDest M.Socksaddr
	pipeW   *io.PipeWriter
	pipeR   *io.PipeReader
	closed  chan struct{}
}

func (a *vmessAdapter) handleMux(ctx context.Context, conn net.Conn, user core.User, body *vmessBodyReader, security byte) error {
	if err := body.writeResponse(conn); err != nil {
		return err
	}
	writer := body.responseWriter(conn)
	source, _ := netip.ParseAddr(remoteIP(conn.RemoteAddr()))
	session := &vmessMuxSession{adapter: a, ctx: ctx, user: user, source: source, writer: writer, streams: make(map[uint16]*vmessMuxStream)}
	// 同 vless mux：任何返回路径都收掉子流并等转发协程退出
	defer func() {
		session.closeAll()
		session.wg.Wait()
	}()
	reader := bufio.NewReaderSize(body, 64*1024)
	for {
		streamID, status, option, network, destination, err := readVMessMuxHeader(reader)
		if err != nil {
			session.closeAll()
			session.wg.Wait()
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return fmt.Errorf("vmess mux header: %w", err)
		}
		var stream *vmessMuxStream
		session.mu.Lock()
		stream = session.streams[streamID]
		session.mu.Unlock()
		switch status {
		case vmessMuxStatusNew:
			if stream != nil {
				return fmt.Errorf("vmess mux duplicate stream %d", streamID)
			}
			if network != vmessMuxNetworkTCP && network != vmessMuxNetworkUDP {
				return fmt.Errorf("vmess mux network %d unsupported", network)
			}
			stream = session.newStream(streamID, network, destination)
		case vmessMuxStatusKeep:
			if stream == nil {
				_ = session.writeClose(streamID, true)
			}
		case vmessMuxStatusEnd:
			if stream != nil {
				session.removeStream(streamID, option&vmessMuxOptionError != 0)
			}
		case vmessMuxStatusKeepAlive:
		default:
			return fmt.Errorf("vmess mux status %d unsupported", status)
		}
		if option&vmessMuxOptionData == 0 {
			continue
		}
		data, dataDestination, err := readVMessMuxData(reader, destination)
		if err != nil {
			session.closeAll()
			session.wg.Wait()
			return fmt.Errorf("vmess mux data: %w", err)
		}
		if stream == nil {
			continue
		}
		if stream.network == vmessMuxNetworkTCP {
			if _, err := stream.pipeW.Write(data); err != nil {
				session.removeStream(streamID, true)
			}
		} else {
			// UDP 每个包可以带自己的目的地址（XUDP）。dest 只在这个主循环里读写，
			// 以值传给转发协程：TCP 流的 dest 在建流时定下、之后不再改（原先这里
			// 无条件回写 stream.dest，与已经起来的 TCP 转发协程读 dest 构成数据竞争）。
			if dataDestination.IsValid() {
				stream.udpDest = dataDestination
			}
			session.wg.Add(1)
			go func(streamID uint16, stream *vmessMuxStream, dest M.Socksaddr, payload []byte) {
				defer session.wg.Done()
				if err := session.forwardMuxUDP(stream, dest, payload); err != nil {
					_ = session.writeClose(streamID, true)
					session.removeStream(streamID, true)
				}
			}(streamID, stream, stream.udpDest, data)
		}
	}
}

func (s *vmessMuxSession) newStream(id uint16, network byte, destination M.Socksaddr) *vmessMuxStream {
	reader, writer := io.Pipe()
	stream := &vmessMuxStream{sessionID: id, network: network, dest: destination, udpDest: destination, pipeW: writer, pipeR: reader, closed: make(chan struct{})}
	s.mu.Lock()
	s.streams[id] = stream
	s.mu.Unlock()
	s.wg.Add(1)
	goGuarded(nil, func() {
		defer s.wg.Done()
		if network == vmessMuxNetworkTCP {
			s.forwardMuxTCP(stream)
		}
	})
	return stream
}

func (s *vmessMuxSession) forwardMuxTCP(stream *vmessMuxStream) {
	if !stream.dest.IsValid() {
		_ = s.writeClose(stream.sessionID, true)
		s.removeStream(stream.sessionID, true)
		return
	}
	meta := route.Meta{Domain: stream.dest.Fqdn, IP: stream.dest.Addr, Port: stream.dest.Port, Network: "tcp", Protocol: "vmess-mux", SourceIP: s.source, UserID: s.user.ID}
	upstream, err := s.adapter.plane.DialTCP(s.ctx, meta, stream.dest)
	if err != nil {
		_ = s.writeClose(stream.sessionID, true)
		s.removeStream(stream.sessionID, true)
		return
	}
	defer upstream.Close()
	conn := &vmessMuxTCPConn{stream: stream, session: s}
	relayMuxTCP(&s.adapter.sessions, s.user, core.RelayOptions{Limiter: s.adapter.limiters.For(s.user)},
		stream.pipeR, conn, func() error { return s.writeClose(stream.sessionID, false) }, upstream)
	s.removeStream(stream.sessionID, false)
}

type vmessMuxTCPConn struct {
	stream  *vmessMuxStream
	session *vmessMuxSession
}

func (c *vmessMuxTCPConn) Write(p []byte) (int, error) {
	return c.session.writeData(c.stream.sessionID, p)
}

func (c *vmessMuxTCPConn) Close() error {
	return c.session.writeClose(c.stream.sessionID, false)
}

func (s *vmessMuxSession) forwardMuxUDP(stream *vmessMuxStream, dest M.Socksaddr, payload []byte) error {
	if !dest.IsValid() {
		return fmt.Errorf("vmess mux UDP destination missing")
	}
	meta := route.Meta{Domain: dest.Fqdn, IP: dest.Addr, Port: dest.Port, Network: "udp", Protocol: "vmess-mux", SourceIP: s.source, UserID: s.user.ID}
	upstream, err := s.adapter.plane.ListenUDP(s.ctx, meta, dest)
	if err != nil {
		return err
	}
	defer upstream.Close()
	// 嗅探包装攒下这一包时 WriteTo 返回 0，真发出去时经它补记；被拦的不发出、不计。
	billUplink(upstream, func(n int64) { s.adapter.addTraffic(s.user, n, 0) })
	destinationAddr, err := resolveUDPAddr(s.ctx, upstream, dest)
	if err != nil {
		return err
	}
	written, err := upstream.WriteTo(payload, destinationAddr)
	if err != nil {
		return err
	}
	// 与 VLESS 的 XUDP 同口径：按 UDP 负载计，上行记写出上游的，下行记写回客户端的。
	// 经 addTraffic → sessions.add 按用户取计数器，不靠外层会话的计数器：主循环的几处
	// 提前返回不等在途的子流，外层会话可能已先注销（这要求 userSessions.add 在取计数器的同一临界区里累加）。
	s.adapter.addTraffic(s.user, int64(written), 0)
	_ = upstream.SetReadDeadline(time.Now().Add(2 * time.Second))
	response := make([]byte, 64<<10)
	n, sourceAddr, err := upstream.ReadFrom(response)
	if err != nil {
		return err
	}
	responseDestination := dest
	if sourceAddr != nil {
		if host, portText, splitErr := net.SplitHostPort(sourceAddr.String()); splitErr == nil {
			if portValue, parseErr := strconv.ParseUint(portText, 10, 16); parseErr == nil {
				responseDestination = M.ParseSocksaddrHostPort(host, uint16(portValue))
			}
		}
	}
	if err := s.writePacketData(stream.sessionID, response[:n], responseDestination); err != nil {
		return err
	}
	s.adapter.addTraffic(s.user, 0, int64(n))
	return nil
}

func (s *vmessMuxSession) writeData(id uint16, data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(data) > 65535 {
		data = data[:65535]
	}
	var header [8]byte
	binary.BigEndian.PutUint16(header[0:2], 4)
	binary.BigEndian.PutUint16(header[2:4], id)
	header[4], header[5] = vmessMuxStatusKeep, vmessMuxOptionData
	binary.BigEndian.PutUint16(header[6:8], uint16(len(data)))
	if _, err := s.writer.Write(header[:]); err != nil {
		return 0, err
	}
	n, err := s.writer.Write(data)
	return n, err
}

func (s *vmessMuxSession) writePacketData(id uint16, data []byte, destination M.Socksaddr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var meta bytes.Buffer
	meta.WriteByte(vmessMuxNetworkUDP)
	if err := vmessAddressSerializer.WriteAddrPort(&meta, destination); err != nil {
		return err
	}
	var header [6]byte
	binary.BigEndian.PutUint16(header[0:2], uint16(meta.Len()+4))
	binary.BigEndian.PutUint16(header[2:4], id)
	header[4], header[5] = vmessMuxStatusKeep, vmessMuxOptionData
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
	_, err := s.writer.Write(data)
	return err
}

func (s *vmessMuxSession) writeClose(id uint16, hasError bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var frame [6]byte
	binary.BigEndian.PutUint16(frame[0:2], 4)
	binary.BigEndian.PutUint16(frame[2:4], id)
	frame[4] = vmessMuxStatusEnd
	if hasError {
		frame[5] = vmessMuxOptionError
	}
	_, err := s.writer.Write(frame[:])
	return err
}

func (s *vmessMuxSession) removeStream(id uint16, withError bool) {
	s.mu.Lock()
	stream := s.streams[id]
	delete(s.streams, id)
	s.mu.Unlock()
	if stream != nil {
		close(stream.closed)
		_ = stream.pipeW.CloseWithError(func() error {
			if withError {
				return io.ErrUnexpectedEOF
			}
			return nil
		}())
	}
}

func (s *vmessMuxSession) closeAll() {
	s.mu.Lock()
	streams := make([]*vmessMuxStream, 0, len(s.streams))
	for id, stream := range s.streams {
		delete(s.streams, id)
		streams = append(streams, stream)
	}
	s.mu.Unlock()
	for _, stream := range streams {
		close(stream.closed)
		_ = stream.pipeW.Close()
	}
}

func readVMessMuxHeader(reader io.Reader) (uint16, byte, byte, byte, M.Socksaddr, error) {
	var fixed [6]byte
	if _, err := io.ReadFull(reader, fixed[:]); err != nil {
		return 0, 0, 0, 0, M.Socksaddr{}, err
	}
	length := int(binary.BigEndian.Uint16(fixed[0:2]))
	if length < 4 || length > 4096 {
		return 0, 0, 0, 0, M.Socksaddr{}, fmt.Errorf("mux metadata length %d invalid", length)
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
		return 0, 0, 0, 0, M.Socksaddr{}, fmt.Errorf("mux destination bytes %x: %w", meta, err)
	}
	return streamID, status, option, network, destination, err
}

func readVMessMuxData(reader io.Reader, destination M.Socksaddr) ([]byte, M.Socksaddr, error) {
	var length [2]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, M.Socksaddr{}, err
	}
	n := int(binary.BigEndian.Uint16(length[:]))
	if n > 65535 {
		return nil, M.Socksaddr{}, fmt.Errorf("mux data length invalid")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, M.Socksaddr{}, err
	}
	return data, destination, nil
}
