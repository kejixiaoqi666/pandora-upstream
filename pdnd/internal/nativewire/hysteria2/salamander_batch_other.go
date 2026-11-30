//go:build !linux

package hysteria2

import (
	"net"

	"github.com/aegispanel/nodeagent/hy3wire"
)

// 非 Linux 没有 recvmmsg / GSO，服务端沿用上游的逐包混淆。
func newServerSalamanderConn(conn net.PacketConn, password []byte) net.PacketConn {
	return NewSalamanderConn(conn, password)
}

// newServerObfs2Conn 同上，obfs2 也逐包处理。
func newServerObfs2Conn(conn net.PacketConn, obfs *obfs2Obfs) net.PacketConn {
	return hy3wire.NewObfs2Conn(conn, obfs.codec, obfs.replay)
}
