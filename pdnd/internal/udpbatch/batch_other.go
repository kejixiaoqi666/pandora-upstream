//go:build !linux

package udpbatch

import "net"

// Wrap 在非 Linux 平台原样返回：没有 sendmmsg/recvmmsg。
func Wrap(_ string, pc net.PacketConn) net.PacketConn { return pc }
