//go:build linux

package core

import (
	"io"
	"net"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
)

const spliceSupported = true

// spliceChunk 是一次 splice 搬运的上限：每搬完一块记一次计数、活动时间与限速。
const spliceChunk = 1 << 20

// copySplice 在两条裸 TCP 之间用 splice(2) 搬运，直到源 EOF 或任一端出错。
//
// 标准库 TCPConn.ReadFrom 对 *io.LimitedReader 包着的 *net.TCPConn 走 splice：字节经
// 内核管道直达对端 socket，不再往用户态拷两遍。但它要搬满 N 字节才返回（中途等可读），
// 所以不能直接给一个大 N：计数、活动时间、限速都要等到搬满才更新，慢连接会被当成
// 空闲回收。这里先在 netpoller 里等源可读（RawConn.Read 的回调，等待期间不占缓冲），
// 醒来用 SIOCINQ 问 socket 里有多少字节，再让 ReadFrom 恰好搬这么多：每次醒来
// ioctl 一次、splice 两次，与原来「读一块写一块」同节奏但没有拷贝。
func (r *relayState) copySplice(dst, src *net.TCPConn, counter *atomic.Int64) (int64, error) {
	relaySpliceSwitches.Add(1)
	rc, err := src.SyscallConn()
	if err != nil {
		return 0, err
	}
	lr := &io.LimitedReader{R: src}
	var written int64
	for {
		avail, eof, err := waitReadable(rc)
		if err != nil {
			return written, err
		}
		if eof {
			return written, nil
		}
		if avail > spliceChunk {
			avail = spliceChunk
		}
		if r.opt.Limiter != nil {
			if err := waitLimiter(r.ctx, r.opt.Limiter, avail); err != nil {
				return written, err
			}
		}
		lr.N = int64(avail)
		n, err := dst.ReadFrom(lr)
		if n > 0 {
			written += n
			if counter != nil {
				counter.Add(n)
			}
			r.touch()
		}
		if err != nil {
			return written, err
		}
		if n == 0 {
			// 问到有字节却一个没搬到：对端在这之间重置了，ReadFrom 对 EOF 不报错，按结束处理。
			return written, nil
		}
	}
}

// waitReadable 在 netpoller 里等 socket 可读，返回可读字节数；对端已半关闭（可读但
// 没有字节、MSG_PEEK 读到 0）时 eof 为真。读截止时间与 Close 照常生效。
func waitReadable(rc syscall.RawConn) (avail int, eof bool, err error) {
	var inner error
	waitErr := rc.Read(func(fd uintptr) bool {
		avail, inner = unix.IoctlGetInt(int(fd), unix.SIOCINQ)
		if inner != nil {
			return true
		}
		if avail > 0 {
			return true
		}
		// 没有字节：要么还没到（EAGAIN，交给 netpoller 等），要么对端已关（读到 0）。
		var one [1]byte
		for {
			n, _, perr := syscall.Recvfrom(int(fd), one[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
			if perr == syscall.EINTR {
				continue
			}
			switch {
			case perr == syscall.EAGAIN:
				return false
			case perr != nil:
				inner = perr
				return true
			case n == 0:
				eof = true
				return true
			default:
				// 窥视与 SIOCINQ 之间刚好到了字节：下一轮回调会问到。
				avail = n
				return true
			}
		}
	})
	if waitErr != nil {
		return 0, false, waitErr
	}
	return avail, eof, inner
}
