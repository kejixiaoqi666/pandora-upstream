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
func (s *Service[U]) ServeTCPFallback(pc net.PacketConn) error {
	tlsConfig, err := s.tlsConfig.STDConfig()
	if err != nil {
		return err
	}
	transport := &quic.Transport{Conn: pc, DisableVersionNegotiationPackets: true}
	listener, err := transport.Listen(tlsConfig, s.quicConfig)
	if err != nil {
		_ = transport.Close()
		return qtls.WrapError(err)
	}
	s.fallbackListener, s.fallbackTransport = listener, transport
	go s.loopConnections(listener)
	return nil
}
