//go:build linux

package udpbatch

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// raiseBuffers 在 SetReadBuffer/SetWriteBuffer 被 net.core.rmem_max/wmem_max 截断（默认约 208 KB）时，
// 用 SO_RCVBUFFORCE/SO_SNDBUFFORCE 再设一次（需要 CAP_NET_ADMIN，节点以 root 运行时可用，没有权限就保持原样）。
// 返回内核报告的实际收发缓冲（Linux 报告值含记账的两倍，所以与目标直接比较是偏宽松的）；取不到返回 0。
func raiseBuffers(c any, want int) (rcv, snd int) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return 0, 0
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return 0, 0
	}
	_ = raw.Control(func(fd uintptr) {
		f := int(fd)
		rcv, snd = bufSize(f, unix.SO_RCVBUF), bufSize(f, unix.SO_SNDBUF)
		if rcv < want {
			if unix.SetsockoptInt(f, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, want) == nil {
				rcv = bufSize(f, unix.SO_RCVBUF)
			}
		}
		if snd < want {
			if unix.SetsockoptInt(f, unix.SOL_SOCKET, unix.SO_SNDBUFFORCE, want) == nil {
				snd = bufSize(f, unix.SO_SNDBUF)
			}
		}
	})
	return rcv, snd
}

func bufSize(fd, opt int) int {
	v, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, opt)
	if err != nil {
		return 0
	}
	return v
}
