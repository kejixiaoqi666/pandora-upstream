package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	"github.com/sagernet/sing/common/uot"
)

// isUOTDestination 报告客户端请求的目标是不是 sing UoT 的魔术地址（v2 或旧版 v1）。
func isUOTDestination(host string) bool {
	return host == uot.MagicAddress || host == uot.LegacyMagicAddress
}

// uotStreamEnv 是一条 UoT 流所在入站给的上下文（AnyTLS 子流、Shadowsocks 连接共用，批 5a 从 AnyTLS 抽出）。
type uotStreamEnv struct {
	protocol string
	plane    DataPlane
	quota    *udpSessionQuota
	limiters *core.SpeedLimiters
	// report 把丢包原因交给入站的观测链（按入站、阶段、分类限频）。
	report func(error)
}

// serveUOT 把一条已鉴权的 UoT 流桥到按包路由的 UDP，直到客户端关流或上游出错。
// 流量记在调用方登记的会话 sess 上（与 TCP 的 relay 同一份计数器），按 UDP 负载字节随收随记，
// 口径与 hysteria2 / TUIC 的 UDP 一致；UoT 帧头不算。meta 由调用方填好来源与用户，Network 固定 udp。
func serveUOT(ctx context.Context, conn net.Conn, version2 bool, meta route.Meta, user core.User, sess *userSession, env uotStreamEnv) error {
	meta.Network = "udp"
	routed := newUOTRoutedPacketConn(ctx, env.plane, meta, uotUDPLimits{
		quota: env.quota, userID: user.ID, limiter: env.limiters.For(user),
		onDrop: func(err error) {
			if errors.Is(err, errUOTTargetLimit) {
				err = udpSessionLimitError(env.protocol)
			}
			env.report(err)
		},
	})
	defer routed.Close()
	packetConn := &uotCountedPacketConn{PacketConn: routed, up: sess.up(), down: sess.down()}
	version := 1
	var request *uot.Request
	if version2 {
		version = uot.Version
		var err error
		request, err = uot.ReadRequest(conn)
		if err != nil || request == nil || !request.Destination.IsValid() || request.Destination.Port == 0 {
			return fmt.Errorf("invalid %s UoT request", env.protocol)
		}
	}
	uotConn := uot.NewServerConn(packetConn, version)
	defer uotConn.Close()
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		// 客户端关了这条 UoT 流就结束整个 UDP 会话：关掉 uotConn，下面阻塞在读上游 UDP 的那一侧随之返回。
		// 不关的话它要等到下一个回包、或整个入站关闭才返回，期间一直占着 goroutine、上游 socket 与在线设备名额。
		defer uotConn.Close()
		if request != nil {
			encoded, err := uot.EncodeRequest(*request)
			if err != nil {
				return
			}
			_, _ = uotConn.Write(encoded.Bytes())
			encoded.Release()
		}
		_, _ = io.Copy(uotConn, conn)
	}()
	_, _ = io.Copy(conn, uotConn)
	_ = conn.Close()
	_ = uotConn.Close()
	<-feedDone
	return nil
}

// uotCountedPacketConn 给 UoT 的上游 UDP 记流量：WriteTo 成功发往上游的负载
// 记上行，ReadFrom 从上游收到的负载记下行；UoT 帧头（地址、长度）不算。
type uotCountedPacketConn struct {
	net.PacketConn
	up, down *atomic.Int64
}

func (c *uotCountedPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if n > 0 {
		c.down.Add(int64(n))
	}
	return n, addr, err
}

func (c *uotCountedPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	n, err := c.PacketConn.WriteTo(p, addr)
	if n > 0 {
		c.up.Add(int64(n))
	}
	return n, err
}
