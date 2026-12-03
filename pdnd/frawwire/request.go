package frawwire

import (
	"context"
	"io"
	"net"
	"time"

	"github.com/aegispanel/nodeagent/internal/streamframe"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
)

const (
	CommandTCP = 1
	CommandUDP = 2
)

// ReadRequest 在已经绑定认证用户的通道内读取目标，不从报文重新接受用户身份。
func ReadRequest(conn net.Conn) (byte, M.Socksaddr, error) {
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return 0, M.Socksaddr{}, errSignal
	}
	var header [2]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil || header[0] != 1 || (header[1] != CommandTCP && header[1] != CommandUDP) {
		return 0, M.Socksaddr{}, errSignal
	}
	dest, err := M.SocksaddrSerializer.ReadAddrPort(conn)
	if err != nil {
		return 0, M.Socksaddr{}, errSignal
	}
	if header[1] == CommandUDP {
		dest, err = streamframe.UDPAssociationDestination(dest)
	} else if !dest.IsValid() || dest.Port == 0 {
		err = errSignal
	}
	if err != nil {
		return 0, M.Socksaddr{}, errSignal
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return 0, M.Socksaddr{}, errSignal
	}
	return header[1], dest, nil
}

func (p *Peer) request(ctx context.Context, command byte, dest M.Socksaddr) (*streamframe.Stream, error) {
	if command == CommandUDP {
		var err error
		dest, err = streamframe.UDPAssociationDestination(dest)
		if err != nil {
			return nil, streamframe.ErrTargetRefused
		}
	} else if command != CommandTCP || !dest.IsValid() || dest.Port == 0 {
		return nil, streamframe.ErrTargetRefused
	}
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := p.Open(requestCtx)
	if err != nil {
		return nil, err
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(requestCtx, func() { _ = conn.Close(); close(stopped) })
	err = streamframe.WriteAll(conn, []byte{1, command})
	if err == nil {
		err = M.SocksaddrSerializer.WriteAddrPort(conn, dest)
	}
	if !stop() {
		<-stopped
	}
	if requestCtx.Err() != nil {
		_ = conn.Close()
		return nil, requestCtx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, errSignal
	}
	return streamframe.Confirm(requestCtx, conn)
}

func (p *Peer) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	return p.request(ctx, CommandTCP, dest)
}

func (p *Peer) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	dest, err := streamframe.UDPAssociationDestination(dest)
	if err != nil {
		return nil, streamframe.ErrTargetRefused
	}
	stream, err := p.request(ctx, CommandUDP, dest)
	if err != nil {
		return nil, err
	}
	// 上行同理：写忙时数据报攒成一条消息发出。
	coalesced := streamframe.Coalesce(stream)
	packet, err := (&uot.Client{Version: uot.Version}).DialConn(coalesced, false, dest)
	if err != nil {
		_ = coalesced.Close()
		return nil, err
	}
	return streamframe.BoundedPacket(packet), nil
}
