package hysteria2

import (
	"net"

	"github.com/sagernet/quic-go"
	qtls "github.com/sagernet/sing-quic"
)

// ServeTCPFallback 让同一个服务端再接一路 QUIC 包：HY3 tcp-fallback 把 TCP 上收到
// 的 QUIC 包汇成 pc（hy3wire.TCPPacketMux）交进来（Pandora 改动，上游没有）。认证、
// 流、DATAGRAM、HY3 协商与 UDP 入口完全同一套代码。
//
// 这一路不开无状态重置、不回版本协商包：每条 TCP 连接只对应一个对端，连接断了对端自然
// 知道，用不着；也省得跟 UDP 那一路的重置密钥搅在一起。前言是公开的固定串，过了 TLS 与
// 前言的对端不一定是自己的客户端，认证照样靠 QUIC 之上的 Hysteria 认证；TCP 入口的名额与
// 空闲期限在 kernel/hysteria2_tcpfallback.go 与 hy3wire.TCPPacketMux。
//
// authenticated 可为 nil；这一路的连接认证成功（hy2 /auth 或 MASQUE）时以连接的对端地址
// （TCP 流的对端，*net.TCPAddr）调用一次，宿主借它把这条 TCP 连接从认证前名额挪到每用户名额。
func (s *Service[U]) ServeTCPFallback(pc net.PacketConn, authenticated func(remote net.Addr, user U)) error {
	tlsConfig, err := s.tlsConfig.STDConfig()
	if err != nil {
		return err
	}
	s.fallbackAuthenticated = authenticated
	transport := &quic.Transport{Conn: pc, DisableVersionNegotiationPackets: true}
	listener, err := transport.Listen(tlsConfig, s.quicConfig)
	if err != nil {
		_ = transport.Close()
		return qtls.WrapError(err)
	}
	s.fallbackListener, s.fallbackTransport = listener, transport
	s.connections.AcceptLoops.Go(func() { s.loopConnections(listener) })
	return nil
}

// notifyFallbackAuthenticated 在连接认证成功后告诉宿主（只对 HY3 tcp-fallback 那一路，Pandora 改动）。
//
// 先按对端地址认出 tcp-fallback 那一路的连接，再读 fallbackAuthenticated：UDP 那一路在 Start 之后就在认证，
// ServeTCPFallback 稍后才写这个字段，UDP 的连接一读就是数据竞争。tcp-fallback 的连接由 ServeTCPFallback
// 写完字段之后起的 loopConnections 建出来，读它有先后关系。
func (s *serverSession[U]) notifyFallbackAuthenticated(user U) {
	remote, ok := s.quicConn.RemoteAddr().(*net.TCPAddr)
	if !ok || s.fallbackAuthenticated == nil {
		return
	}
	s.fallbackAuthenticated(remote, user)
}
