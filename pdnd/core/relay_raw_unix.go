//go:build unix

package core

import (
	"io"
	"sync/atomic"
	"syscall"
)

const rawCopySupported = true

// copyRaw 从裸 TCP 读：在 RawConn.Read 的回调里才从池里借缓冲做一次非阻塞读，
// 读不到（EAGAIN）就把缓冲还回去、交给 netpoller 等可读。空闲连接因此不持有
// 任何拷贝缓冲；读截止时间与 Close 照常生效（等待在 netpoller 里）。
// src 是 rc 所属的连接，只用来在每块之后查目标是否也变成了裸 TCP（见 spliceEnds）。
func (r *relayState) copyRaw(dst io.Writer, src io.Reader, rc rawReader, counter *atomic.Int64) (int64, error) {
	var written int64
	var bp *[]byte
	var n int
	var readErr error
	readCB := func(fd uintptr) bool {
		if bp == nil {
			bp = getBigBuf()
		}
		for {
			n, readErr = syscall.Read(int(fd), *bp)
			if readErr != syscall.EINTR {
				break
			}
		}
		if readErr == syscall.EAGAIN {
			putBigBuf(bp)
			bp = nil
			return false
		}
		return true
	}
	for {
		bp = nil
		n = 0
		readErr = nil
		err := rc.Read(readCB)
		if err != nil {
			if bp != nil {
				putBigBuf(bp)
			}
			return written, err
		}
		if readErr != nil {
			putBigBuf(bp)
			return written, readErr
		}
		if n <= 0 {
			putBigBuf(bp)
			return written, nil
		}
		nw, writeErr := r.emit(dst, (*bp)[:n], counter)
		putBigBuf(bp)
		written += int64(nw)
		if writeErr != nil {
			return written, writeErr
		}
		// 目标刚切成裸 TCP 透传（Vision 直通的下行）：两端都是裸 TCP，改用 splice。
		if d, s := r.spliceEnds(dst, src); d != nil {
			n, err := r.copySplice(d, s, counter)
			return written + n, err
		}
	}
}
