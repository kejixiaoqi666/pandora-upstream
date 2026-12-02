//go:build !linux

package kernel

import "net"

// newHysteria2HopPacketConn 聚合主端口与跳跃端口。非 Linux 没有 recvmmsg / GSO，逐包收发。
func newHysteria2HopPacketConn(mainConn net.PacketConn, extraConns []net.PacketConn) net.PacketConn {
	return newHysteria2HopGenericConn(mainConn, extraConns)
}
