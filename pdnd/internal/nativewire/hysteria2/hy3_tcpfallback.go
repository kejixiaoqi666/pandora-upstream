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
// 这一路不开无状态重置、不回版本协商包：TCP 上来的包都是过了 TLS 与前言的，对端
// 一定是自己的客户端，用不着；也省得跟 UDP 那一路的重置密钥搅在一起。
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
