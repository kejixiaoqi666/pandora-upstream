package kernel

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
)

// relayStreamUOT 为已授权的 Fless/Fraw 子流桥接既有 UoT v2；用户与协议事实由调用方绑定。
func relayStreamUOT(ctx context.Context, stream net.Conn, plane DataPlane, meta route.Meta, user core.User, sess *userSession, quota *udpSessionQuota, limiters *core.SpeedLimiters, onDrop func(error)) error {
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	request, err := uot.ReadRequest(stream)
	if err != nil || request == nil {
		return errors.New("invalid UoT request")
	}
	destination, err := streamframe.UDPAssociationDestination(request.Destination)
	if err != nil || (request.IsConnect && destination.Port == 0) {
		return errors.New("invalid UoT request")
	}
	request.Destination = destination
	_ = stream.SetReadDeadline(time.Time{})
	routed := newUOTRoutedPacketConn(ctx, plane, meta, uotUDPLimits{quota: quota, userID: user.ID, limiter: limiters.For(user), onDrop: onDrop})
	defer routed.Close()
	counted := &streamCountedPacket{PacketConn: routed, sess: sess}
	bridge := uot.NewServerConn(counted, uot.Version)
	defer bridge.Close()
	encoded, err := uot.EncodeRequest(*request)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer bridge.Close()
		defer encoded.Release()
		if _, err := bridge.Write(encoded.Bytes()); err == nil {
			_, _ = io.Copy(bridge, stream)
		}
	}()
	_, err = io.Copy(stream, bridge)
	_ = stream.Close()
	_ = bridge.Close()
	<-done
	// 客户端结束上行时由上面的 goroutine 关掉 UoT 桥，下行读到的 ErrClosedPipe 是正常收尾，不是失败。
	if errors.Is(err, io.ErrClosedPipe) {
		return nil
	}
	return err
}

type streamCountedPacket struct {
	net.PacketConn
	sess *userSession
}

func (c *streamCountedPacket) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if n > 0 {
		c.sess.down().Add(int64(n))
	}
	return n, addr, err
}
func (c *streamCountedPacket) WriteTo(p []byte, addr net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(p, addr)
	if n > 0 {
		c.sess.up().Add(int64(n))
	}
	return n, err
}

// sourceMeta 是认证入口观察到的地址，而不是客户端在通道里自报的来源。
func sourceMeta(protocol string, user core.User, source M.Socksaddr, network string) route.Meta {
	return route.Meta{Network: network, Protocol: protocol, SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
}
