package flesswire

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"

	"github.com/aegispanel/nodeagent/internal/streamframe"
)

// 内部前言固定44字节：版本/地址族/保留2字节/scope16/IP16/端口2/保留6字节。
// 只有通过mTLS与入口证书白名单后才读取；来源只允许入口报告其socket观察到的值。
func writeRelayHeader(w io.Writer, scope [16]byte, source net.Addr) error {
	if source == nil || scope == [16]byte{} {
		return errRelay
	}
	address, err := netip.ParseAddrPort(source.String())
	if err != nil || address.Port() == 0 || address.Addr().Zone() != "" {
		return errRelay
	}
	ip := address.Addr().Unmap()
	if ip.IsUnspecified() || ip.IsMulticast() {
		return errRelay
	}
	var header [44]byte
	header[0], header[1] = 1, 6
	if ip.Is4() {
		header[1] = 4
	}
	copy(header[4:20], scope[:])
	ip16 := ip.As16()
	copy(header[20:36], ip16[:])
	binary.BigEndian.PutUint16(header[36:38], address.Port())
	return streamframe.WriteAll(w, header[:])
}

func readRelayHeader(r io.Reader, scope [16]byte) (*net.TCPAddr, error) {
	var header [44]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, errRelay
	}
	if header[0] != 1 || (header[1] != 4 && header[1] != 6) || header[2] != 0 || header[3] != 0 || scope == [16]byte{} {
		return nil, errRelay
	}
	var received [16]byte
	copy(received[:], header[4:20])
	if received != scope {
		return nil, errRelay
	}
	for _, value := range header[38:] {
		if value != 0 {
			return nil, errRelay
		}
	}
	var ip16 [16]byte
	copy(ip16[:], header[20:36])
	ip := netip.AddrFrom16(ip16).Unmap()
	port := binary.BigEndian.Uint16(header[36:38])
	if ip.IsUnspecified() || ip.IsMulticast() || port == 0 || (header[1] == 4) != ip.Is4() {
		return nil, errRelay
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, port)), nil
}

type relaySourceConn struct {
	net.Conn
	source net.Addr
}

func (c *relaySourceConn) RemoteAddr() net.Addr { return c.source }
