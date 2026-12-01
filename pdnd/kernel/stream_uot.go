package kernel

import (
	"context"
	"errors"
	"net"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// relayStreamUOT 为已授权的 Fless/Fraw 子流桥接既有 UoT v2（帧收发见 uot_serve.go）；用户与协议事实由调用方绑定。
func relayStreamUOT(ctx context.Context, stream net.Conn, plane DataPlane, meta route.Meta, user core.User, sess *userSession, quota *udpSessionQuota, limiters *core.SpeedLimiters, onDrop func(error)) error {
	request, err := readUOTRequest(stream)
	if err != nil {
		return err
	}
	destination, err := streamframe.UDPAssociationDestination(request.Destination)
	if err != nil || (request.IsConnect && destination.Port == 0) {
		return errors.New("invalid UoT request")
	}
	request.Destination = destination
	return relayUOT(ctx, stream, request, meta, user, sess, uotStreamEnv{protocol: meta.Protocol, plane: plane, quota: quota, limiters: limiters, report: onDrop})
}

// sourceMeta 是认证入口观察到的地址，而不是客户端在通道里自报的来源。
func sourceMeta(protocol string, user core.User, source M.Socksaddr, network string) route.Meta {
	return route.Meta{Network: network, Protocol: protocol, SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
}
