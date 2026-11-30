package hy3wire

import (
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FEC：代理 UDP 的 DATAGRAM 分组异或校验（能力名 fec）。
//
// 协商之后，这个方向上的每个 DATAGRAM 前面加 4 字节头：
//
//	组号 u16 ‖ 序号 u8 ‖ 组内数据包数 u8
//
// 数据包：序号 0..k-1，数据包数写 0（发的时候还不知道这组最后有几个）。
// 校验包：序号 0xFF，数据包数写实际个数 n，内容是本组每个数据包「长度 u16 ‖ 数据」
// 按最长者补零后逐字节异或。组内丢 1 个数据包时，收到的 n−1 个与校验包异或就是
// 丢的那个。
//
// 数据包到了就交，不等组满、不加延迟；组满（k 个）立即发校验包，组没满但
// FECFlushAfter 内没有新包也发（突发结束时的尾包也有保护）。
const (
	FECHeaderLen = 4
	// FECOverhead 是开 FEC 后单个 DATAGRAM 可用负载的减少量：数据包头 4 字节，
	// 校验包还多 2 字节长度，数据包必须给它留出来，校验包才装得下。
	FECOverhead   = FECHeaderLen + 2
	fecParityIdx  = 0xFF
	FECMinGroup   = 2
	FECMaxGroup   = 32
	FECFlushAfter = 20 * time.Millisecond
	// HeaderFEC 是认证请求 / 响应里的组大小参数，形如 k=8。
	HeaderFEC = "Hysteria-FEC"
	// FECDefaultGroup 是不带参数时的组大小（校验开销 1/8）。
	FECDefaultGroup = 8
	// fecMaxDatagram 是单个 DATAGRAM 的上限（够装下任何路径 MTU 的包）。
	fecMaxDatagram = 1500
	// fecRing 是收端同时跟踪的组数。
	fecRing = 16
)

// FormatFECParam 写认证头里的组大小参数。
func FormatFECParam(k int) string { return "k=" + strconv.Itoa(k) }

// ParseFECParam 读组大小参数：缺省 FECDefaultGroup，超界夹到 [FECMinGroup, FECMaxGroup]。
func ParseFECParam(value string) int {
	k := FECDefaultGroup
	if v, ok := strings.CutPrefix(strings.TrimSpace(value), "k="); ok {
		if n, err := strconv.Atoi(v); err == nil {
			k = n
		}
	}
	return min(max(k, FECMinGroup), FECMaxGroup)
}

// FECEncoder 是一个方向的发端，可并发调用（内部一把锁，发送也在锁内，保证
// 数据包与校验包的顺序和组号一致）。
type FECEncoder struct {
	mu      sync.Mutex
	k       int
	send    func([]byte) error
	group   uint16
	n       int
	maxLen  int
	parity  [fecMaxDatagram + 2]byte
	scratch [FECHeaderLen + fecMaxDatagram]byte
	timer   *time.Timer
	closed  bool
}

// NewFECEncoder 建一个发端，send 是真正发 DATAGRAM 的函数（会复制内容）。
func NewFECEncoder(k int, send func([]byte) error) *FECEncoder {
	e := &FECEncoder{k: min(max(k, FECMinGroup), FECMaxGroup), send: send}
	e.timer = time.AfterFunc(time.Hour, e.flush)
	e.timer.Stop()
	return e
}

// ErrFECTooLarge 表示负载超过 FEC 能保护的单包上限。
var ErrFECTooLarge = errors.New("hy3 fec: datagram too large")

// Send 发一个数据包；组满时紧接着发校验包。
func (e *FECEncoder) Send(payload []byte) error {
	if len(payload) > fecMaxDatagram-FECOverhead {
		return ErrFECTooLarge
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errors.New("hy3 fec: closed")
	}
	if e.n == 0 {
		e.timer.Reset(FECFlushAfter)
	}
	hdr := e.scratch[:FECHeaderLen]
	binary.BigEndian.PutUint16(hdr[0:2], e.group)
	hdr[2], hdr[3] = byte(e.n), 0
	framed := append(hdr, payload...)
	// 校验累加的是「长度 ‖ 数据」，长度在前，恢复时才知道补了多少零。
	var lenBuf [2]byte
	binary.BigEndian.PutUint16(lenBuf[:], uint16(len(payload)))
	xorInto(e.parity[:2], lenBuf[:])
	xorInto(e.parity[2:], payload)
	e.maxLen = max(e.maxLen, len(payload))
	e.n++
	if err := e.send(framed); err != nil {
		return err
	}
	if e.n >= e.k {
		return e.emitParityLocked()
	}
	return nil
}

func (e *FECEncoder) flush() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed && e.n > 0 {
		_ = e.emitParityLocked()
	}
}

// emitParityLocked 发校验包并开新组（持锁调用）。
func (e *FECEncoder) emitParityLocked() error {
	e.timer.Stop()
	size := 2 + e.maxLen
	out := e.scratch[:FECHeaderLen+size]
	binary.BigEndian.PutUint16(out[0:2], e.group)
	out[2], out[3] = fecParityIdx, byte(e.n)
	copy(out[FECHeaderLen:], e.parity[:size])
	clear(e.parity[:size])
	e.group++
	e.n, e.maxLen = 0, 0
	return e.send(out)
}

// Close 停掉补发计时；之后的 Send 报错。
func (e *FECEncoder) Close() {
	e.mu.Lock()
	e.closed = true
	e.timer.Stop()
	e.mu.Unlock()
}

// FECDecoder 是一个方向的收端，只能在单个 goroutine 里用。
type FECDecoder struct {
	groups [fecRing]fecGroup
	// recovered 是靠校验包恢复出来的包数（诊断与测试用，别的 goroutine 会读）。
	recovered atomic.Uint64
}

type fecGroup struct {
	used   bool
	id     uint16
	seen   uint64
	got    int
	count  int
	parity bool
	done   bool
	acc    [fecMaxDatagram + 2]byte
	accLen int
}

// ErrFECMalformed 表示头不对。
var ErrFECMalformed = errors.New("hy3 fec: malformed datagram")

// Feed 收一个带 FEC 头的 DATAGRAM，把可交付的数据包逐个交给 deliver：通常是
// 它自己（datagram 的子切片），恢复时多交一个（新分配的）。两种切片都归调用方，
// 解码器之后不再碰它们。
func (d *FECDecoder) Feed(datagram []byte, deliver func([]byte)) error {
	if len(datagram) < FECHeaderLen {
		return ErrFECMalformed
	}
	id := binary.BigEndian.Uint16(datagram[0:2])
	idx, count := int(datagram[2]), int(datagram[3])
	body := datagram[FECHeaderLen:]
	g := &d.groups[int(id)%fecRing]
	if !g.used || g.id != id {
		g.used, g.id, g.seen, g.got, g.count, g.parity, g.done, g.accLen = true, id, 0, 0, 0, false, false, 0
		clear(g.acc[:])
	}
	if idx == fecParityIdx {
		if g.parity || count == 0 || count > FECMaxGroup || len(body) > len(g.acc) {
			return ErrFECMalformed
		}
		g.parity, g.count = true, count
		xorInto(g.acc[:], body)
		g.accLen = max(g.accLen, len(body))
		d.tryRecover(g, deliver)
		return nil
	}
	if idx >= FECMaxGroup || len(body)+2 > len(g.acc) {
		return ErrFECMalformed
	}
	if g.seen&(1<<idx) != 0 {
		return nil
	}
	g.seen |= 1 << idx
	g.got++
	deliver(body)
	if !g.done {
		var lenBuf [2]byte
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(body)))
		xorInto(g.acc[:2], lenBuf[:])
		xorInto(g.acc[2:], body)
		g.accLen = max(g.accLen, 2+len(body))
		d.tryRecover(g, deliver)
	}
	return nil
}

// tryRecover：校验包到了、组内正好缺一个数据包时，累加值就是缺的那个。恢复后把它
// 的序号记为已见，原包晚到也不会再交一次。
func (d *FECDecoder) tryRecover(g *fecGroup, deliver func([]byte)) {
	if g.done || !g.parity {
		return
	}
	if g.got >= g.count {
		g.done = true
		return
	}
	if g.got != g.count-1 {
		return
	}
	g.done = true
	missing := -1
	for i := 0; i < g.count; i++ {
		if g.seen&(1<<i) == 0 {
			missing = i
			break
		}
	}
	size := int(binary.BigEndian.Uint16(g.acc[:2]))
	if missing < 0 || size+2 > g.accLen {
		return
	}
	g.seen |= 1 << missing
	d.recovered.Add(1)
	// 累加缓冲下一组还要用，恢复出来的包复制一份交出去（只在丢包时才有这次分配）。
	deliver(append([]byte(nil), g.acc[2:2+size]...))
}

// Recovered 返回靠校验包恢复出来的包数。
func (d *FECDecoder) Recovered() uint64 { return d.recovered.Load() }

func xorInto(dst, src []byte) {
	subtle.XORBytes(dst[:len(src)], dst[:len(src)], src)
}
