//go:build !linux

package core

import (
	"io"
	"net"
	"sync/atomic"
)

// 只有 Linux 的 TCPConn.ReadFrom 走 splice(2)（生产只跑 Linux）；别的平台 spliceEnds 一律返回 nil，
// 转发仍按原来的拷贝路径走。
const spliceSupported = false

func (r *relayState) copySplice(dst, src *net.TCPConn, counter *atomic.Int64) (int64, error) {
	return 0, io.ErrUnexpectedEOF
}
