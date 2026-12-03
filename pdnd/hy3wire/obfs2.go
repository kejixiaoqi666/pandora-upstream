package hy3wire

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// obfs2 是 HY3 的包级混淆，取代 Salamander（只有异或、没有完整性校验）。
//
// 线格式（每个 UDP 包一份，与 QUIC 包一一对应）：
//
//	nonce[24] ‖ XChaCha20-Poly1305( ts[4] ‖ padLen[2] ‖ QUIC 包 ‖ 填充[padLen] )
//
// 密钥由口令经 HKDF（SHA-256，info 见 obfs2Info）派生。nonce 每包随机：XChaCha 的
// 24 字节 nonce 随机取不会撞（12 字节的 ChaCha20-Poly1305 一把钥匙随机 nonce
// 只能用 2^32 包，忙的节点半天就到）。
//
// 比 Salamander 多出来的三件事：
//   - 校验不过的包当场丢，什么都不回：随机探测包到不了 QUIC 栈；
//   - 握手包（QUIC 长包头）查时间戳窗口与 nonce 是否见过：重放截获的 Initial
//     不会让服务端回包，探测者没法借重放确认这里有服务；
//   - 小包随机补长，打散 ACK 等短包的长度分布。
//
// 开销 46 字节（Salamander 8 字节），换来认证与防重放。
const (
	Obfs2NonceSize = chacha20poly1305.NonceSizeX
	obfs2HeaderLen = 6
	// Obfs2Overhead 是不补长时每包多出的字节数。
	Obfs2Overhead = Obfs2NonceSize + chacha20poly1305.Overhead + obfs2HeaderLen
	// Obfs2MaxPad 是单包补长上限。
	Obfs2MaxPad = 255
	// obfs2PadBelow 以下长度的包才补长：大包本来就接近 MTU，补了反而可能超长被丢，
	// 也省得破坏 GSO 的等长分段。
	obfs2PadBelow = 1200
	// Obfs2ReplayWindow 是握手包时间戳允许的偏差，也是 nonce 记多久。
	Obfs2ReplayWindow = 120 * time.Second
)

const obfs2Info = "hy3 obfs2 v1"

// ErrObfs2Short 表示包短于最小开销。
var ErrObfs2Short = errors.New("hy3 obfs2: packet too short")

// Obfs2 是一把 obfs2 钥匙，可并发使用。
type Obfs2 struct {
	aead cipher.AEAD
}

// NewObfs2 由口令派生钥匙。口令不能为空。
func NewObfs2(password string) (*Obfs2, error) {
	if password == "" {
		return nil, errors.New("hy3 obfs2: empty password")
	}
	key, err := hkdf.Key(sha256.New, []byte(password), nil, obfs2Info, chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	return &Obfs2{aead: aead}, nil
}

// PadFor 给长度 n 的包挑补长字节数：只有短包补，r 是调用方给的随机字节。
func PadFor(n int, r byte) int {
	if n >= obfs2PadBelow {
		return 0
	}
	return min(int(r), obfs2PadBelow-n)
}

// Seal 把 payload 封成一个线上包写进 dst（dst 至少 len(payload)+Obfs2Overhead+pad），
// 返回写入长度。nonce 由调用方给（24 字节随机），填充字节取零：加密后与随机无异。
// dst 与 payload 不能重叠。
func (o *Obfs2) Seal(dst, nonce, payload []byte, pad int, now time.Time) int {
	copy(dst, nonce[:Obfs2NonceSize])
	plain := dst[Obfs2NonceSize : Obfs2NonceSize+obfs2HeaderLen+len(payload)+pad]
	binary.BigEndian.PutUint32(plain[0:4], uint32(now.Unix()))
	binary.BigEndian.PutUint16(plain[4:6], uint16(pad))
	copy(plain[obfs2HeaderLen:], payload)
	clear(plain[obfs2HeaderLen+len(payload):])
	sealed := o.aead.Seal(plain[:0], dst[:Obfs2NonceSize], plain, nil)
	return Obfs2NonceSize + len(sealed)
}

// Open 原地解开一个线上包：成功时 QUIC 包被挪到 p 的开头，返回它的长度、包里的
// 时间戳与 nonce 副本（给 ReplayGuard 用）。校验不过返回 ok=false，p 的内容不再可用。
func (o *Obfs2) Open(p []byte) (n int, ts uint32, nonce [Obfs2NonceSize]byte, ok bool) {
	if len(p) < Obfs2Overhead {
		return 0, 0, nonce, false
	}
	copy(nonce[:], p[:Obfs2NonceSize])
	// nonce 传 p 里的那段而不是数组的切片：数组切片经接口传进去会逃逸，每包一次分配。
	// 原地解密从 p[Obfs2NonceSize:] 写起，不会碰到 nonce。
	plain, err := o.aead.Open(p[Obfs2NonceSize:Obfs2NonceSize], p[:Obfs2NonceSize], p[Obfs2NonceSize:], nil)
	if err != nil || len(plain) < obfs2HeaderLen {
		return 0, 0, nonce, false
	}
	ts = binary.BigEndian.Uint32(plain[0:4])
	pad := int(binary.BigEndian.Uint16(plain[4:6]))
	n = len(plain) - obfs2HeaderLen - pad
	if n < 0 {
		return 0, 0, nonce, false
	}
	copy(p, plain[obfs2HeaderLen:obfs2HeaderLen+n])
	return n, ts, nonce, true
}

// IsLongHeader 判断 QUIC 包是不是长包头（握手阶段的 Initial / Handshake / 0-RTT）。
func IsLongHeader(packet []byte) bool {
	return len(packet) > 0 && packet[0]&0x80 != 0
}

// ReplayGuard 记最近见过的握手包 nonce（服务端用）。只有通过 AEAD 校验的长包头
// 包才进来，伪造不了，表的大小只随真实握手量增长；按时间分代整代丢弃。
//
// 时间戳允许偏差 W，所以一个在 t 时刻收下的包，它的 ts 最晚是 t+W，重放最晚在
// t+2W 还能过时间窗。每 W 换一代、留三代，一个 nonce 至少记 2W，覆盖整段。
type ReplayGuard struct {
	mu     sync.Mutex
	window time.Duration
	genAt  time.Time
	gens   [3]map[[Obfs2NonceSize]byte]struct{}
}

// replayGenMax 是一代最多记的 nonce 数，满了提前换代（握手量异常大时宁可窗口
// 变短，也不让内存无界）。
const replayGenMax = 1 << 16

// NewReplayGuard 建一个防重放表；window 非正时用 Obfs2ReplayWindow。
func NewReplayGuard(window time.Duration) *ReplayGuard {
	if window <= 0 {
		window = Obfs2ReplayWindow
	}
	g := &ReplayGuard{window: window}
	for i := range g.gens {
		g.gens[i] = make(map[[Obfs2NonceSize]byte]struct{})
	}
	return g
}

// Accept 判断一个握手包该不该收：时间戳偏差超出窗口、或 nonce 见过，返回 false。
func (g *ReplayGuard) Accept(nonce [Obfs2NonceSize]byte, ts uint32, now time.Time) bool {
	skew := now.Unix() - int64(ts)
	if skew < 0 {
		skew = -skew
	}
	if time.Duration(skew)*time.Second > g.window {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Sub(g.genAt) >= g.window || len(g.gens[0]) >= replayGenMax {
		g.gens[2], g.gens[1], g.gens[0] = g.gens[1], g.gens[0], make(map[[Obfs2NonceSize]byte]struct{}, len(g.gens[0]))
		g.genAt = now
	}
	for _, gen := range g.gens {
		if _, seen := gen[nonce]; seen {
			return false
		}
	}
	g.gens[0][nonce] = struct{}{}
	return true
}
