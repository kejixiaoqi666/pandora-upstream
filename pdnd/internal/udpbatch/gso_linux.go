//go:build linux

package udpbatch

import (
	"errors"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/net/ipv4"
)

// UDP GSO（UDP_SEGMENT）：同一目的、报文长度相同的相邻报文并成一条消息发给内核，
// 由内核（或网卡）一次切成多个数据报，省掉逐包的内核发送路径。线上字节不变。
//
// SCTP 在有积压时会连续发出等长的满包，这正是 GSO 能合并的形状；ACK 之类的小包断开合并，照常单发。
// 内核或网卡不支持（旧内核、虚拟网卡缺校验和卸载等）时第一次失败就永久退回只用 sendmmsg。

const (
	solUDP     = 17  // SOL_UDP
	udpSegment = 103 // UDP_SEGMENT
	gsoMaxSegs = 32  // 单条消息最多段数（内核上限 64，批大小也只有 32）
	gsoMaxSize = 60000
)

// gsoEnabled 为 false 时不合并（运维开关，也用于同机对照）。
var gsoEnabled = os.Getenv("PDND_UDP_GSO") != "0"

// oobBuf 是一条 UDP_SEGMENT 控制消息的缓冲；零长度的 uint64 数组保证 8 字节对齐，才能按 Cmsghdr 写。
type oobBuf struct {
	_ [0]uint64
	b [32]byte
}

// sendState 是发送协程的暂存区，只由 writeLoop 使用。
type sendState struct {
	msgs   []ipv4.Message
	counts []int // 每条消息包含的报文数
	bufs   [][]byte
	oobs   [batchMax]oobBuf
}

func newSendState() *sendState {
	return &sendState{
		msgs:   make([]ipv4.Message, 0, batchMax),
		counts: make([]int, 0, batchMax),
		bufs:   make([][]byte, 0, batchMax),
	}
}

func sameAddr(a, b *net.UDPAddr) bool {
	return a == b || (a.Port == b.Port && a.Zone == b.Zone && a.IP.Equal(b.IP))
}

// build 把 batch 切成待发消息：gso 为真时，同目的、长度不超过首个、且只有最后一个可以更短的相邻报文并成一条。
func (s *sendState) build(batch []outPkt, gso bool) {
	s.msgs, s.counts, s.bufs = s.msgs[:0], s.counts[:0], s.bufs[:0]
	for i := 0; i < len(batch); {
		j := i + 1
		if gso && batch[i].n > 0 {
			size, total := batch[i].n, batch[i].n
			for j < len(batch) && j-i < gsoMaxSegs && total+batch[j].n <= gsoMaxSize &&
				batch[j].n > 0 && batch[j].n <= size && sameAddr(batch[i].addr, batch[j].addr) {
				total += batch[j].n
				j++
				if batch[j-1].n < size {
					break // 更短的报文只能当最后一段
				}
			}
		}
		start := len(s.bufs)
		for k := i; k < j; k++ {
			s.bufs = append(s.bufs, (*batch[k].buf)[:batch[k].n])
		}
		m := ipv4.Message{Buffers: s.bufs[start:len(s.bufs):len(s.bufs)], Addr: batch[i].addr}
		if j-i > 1 {
			o := &s.oobs[len(s.msgs)]
			m.OOB = putSegmentCmsg(o, uint16(batch[i].n))
		}
		s.msgs = append(s.msgs, m)
		s.counts = append(s.counts, j-i)
		i = j
	}
}

// putSegmentCmsg 在 o 里写一条 SOL_UDP/UDP_SEGMENT 控制消息，返回它的有效部分。
func putSegmentCmsg(o *oobBuf, size uint16) []byte {
	space := syscall.CmsgSpace(2)
	b := o.b[:space]
	clear(b)
	h := (*syscall.Cmsghdr)(unsafe.Pointer(&b[0]))
	h.Level = solUDP
	h.Type = udpSegment
	h.SetLen(syscall.CmsgLen(2))
	*(*uint16)(unsafe.Pointer(&b[syscall.CmsgLen(0)])) = size
	return b
}

// gsoUnsupported 判断发送错误是不是「这条路径不支持 GSO」：旧内核、网卡缺校验和卸载、段长超出路径 MTU 等。
func gsoUnsupported(err error) bool {
	return errors.Is(err, syscall.EIO) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.EMSGSIZE)
}

// gsoSent 统计经 GSO 消息发出的报文数（测试与排查用）。
var gsoSent atomic.Uint64

// 忙时微合批：发送协程醒来时，若刚发过（microBusy 内）而队里不足 microWant 个，先让出一下再等 microSleep，
// 凑成一批再发，让 sendmmsg 与 GSO 真正有东西可合。空闲时（距上次发送超过 microBusy）不等，延迟不变。
// PDND_UDP_MICROBATCH=0 关闭。
const (
	microWant  = 8
	microBusy  = 200 * time.Microsecond
	microSleep = 30 * time.Microsecond
)

var microBatch = func() *atomic.Bool { b := new(atomic.Bool); b.Store(os.Getenv("PDND_UDP_MICROBATCH") != "0"); return b }()
