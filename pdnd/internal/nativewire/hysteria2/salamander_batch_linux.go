//go:build linux

package hysteria2

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"net"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/aegispanel/nodeagent/hy3wire"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/net/ipv4"
)

// 服务端的批量混淆（Pandora 改动，上游没有）。Salamander 与 HY3 的 obfs2 共用。
//
// 上游 SalamanderPacketConn 只是个 net.PacketConn 包装：quic-go 认不出它是 UDP
// socket，退回逐包 ReadFrom / WriteTo，没有 recvmmsg、没有 GSO，开混淆的入站每
// Gbps 要多花约一核。这里让混淆层自己实现 quic-go 认的接口：
//
//   - OOBCapablePacketConn（ReadMsgUDP / WriteMsgUDP / SyscallConn / SetReadBuffer）
//     与 batchConn（ReadBatch）：quic-go 于是照常走 recvmmsg 批量收、GSO 合包发；
//   - ReadBatch 收完一批后逐包原地解混淆（packetObfs.open）；解不开的包（obfs2 校验
//     不过、重放）长度置 0，quic-go 当空包丢掉，不回任何东西；
//   - WriteMsgUDP 遇到 GSO（控制信息里有 UDP_SEGMENT，b 是若干等长段拼接）时，
//     逐段各自封装（GSO 的段不补长，保持等长），段长改为原段长 + 定长开销后整条交给内核。
//
// 线上每个 UDP 包与逐包实现逐字节同格式。只暴露上面这些方法，不内嵌
// *net.UDPConn：任何未混淆的收发方法都不透出。
//
// 升级注意：SyscallConn 是给 quic-go 读侧批量用的。sagernet/quic-go 的
// v0.61.0-sing-box-mod.* 这条线（sing-quic 0.7 起要求其中的 mod.6）见到 syscall.Conn
// 就直接对 fd sendmsg，发包不再经过 WriteMsgUDP，等于明文 QUIC 上线、开混淆的入站整个不通。
// 所以 quic-go 最高到 v0.59.0-sing-box-mod.5（v0.59.0 这条线的最后一个 tag；相对 mod.4
// 只加两个 DATAGRAM 参数字段，不碰发包）、sing-quic 停在 v0.6.1（用户 10-21 定、11-30
// 放到 mod.5）；进 v0.61.0 线之前先解决发送路径，守卫是 Linux 上的 kernel
// TestHysteria2SalamanderBulkTCPAndUDP。

const udpSegmentOption = 103 // linux/udp.h 的 UDP_SEGMENT

// quic-go 认这两个接口才走批量收与 GSO（sys_conn.go 的 OOBCapablePacketConn 与
// sys_conn_oob.go 的 batchConn）。
var _ interface {
	ReadMsgUDP(b, oob []byte) (n, oobn, flags int, addr *net.UDPAddr, err error)
	WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (n, oobn int, err error)
	SyscallConn() (syscall.RawConn, error)
	SetReadBuffer(int) error
	ReadBatch([]ipv4.Message, int) (int, error)
	net.PacketConn
} = (*batchObfsConn)(nil)

// batchUDPConn 是批量混淆层对底层的要求：裸 UDP socket（udpBatchConn 补上 recvmmsg），
// 或 kernel 的跳跃聚合连接（自己实现 ReadBatch，跨全部端口收包、按收包端口回包）。
type batchUDPConn interface {
	net.PacketConn
	ReadMsgUDP(b, oob []byte) (n, oobn, flags int, addr *net.UDPAddr, err error)
	WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (n, oobn int, err error)
	SyscallConn() (syscall.RawConn, error)
	SetReadBuffer(int) error
	SetWriteBuffer(int) error
	ReadBatch([]ipv4.Message, int) (int, error)
}

// udpBatchConn 给裸 *net.UDPConn 补上 ReadBatch。
type udpBatchConn struct {
	*net.UDPConn
	batch *ipv4.PacketConn
}

func (c udpBatchConn) ReadBatch(ms []ipv4.Message, flags int) (int, error) {
	return c.batch.ReadBatch(ms, flags)
}

// batchUnder 取底层的批量接口；不是 UDP socket 也没有批量接口时返回 false。
func batchUnder(conn net.PacketConn) (batchUDPConn, bool) {
	switch pc := conn.(type) {
	case *net.UDPConn:
		return udpBatchConn{UDPConn: pc, batch: ipv4.NewPacketConn(pc)}, true
	case batchUDPConn:
		return pc, true
	default:
		return nil, false
	}
}

type batchObfsConn struct {
	conn batchUDPConn
	obfs packetObfs
	// writeBuffers 是 GSO 发送时封装后的输出缓冲。
	writeBuffers sync.Pool
}

func newBatchObfsConn(under batchUDPConn, obfs packetObfs) *batchObfsConn {
	c := &batchObfsConn{conn: under, obfs: obfs}
	c.writeBuffers.New = func() any {
		b := make([]byte, 0, 1<<16+64*(obfs.segmentOverhead()+obfs.randSize()))
		return &b
	}
	return c
}

// newServerSalamanderConn 给服务端监听连接套上 Salamander：Linux 上的裸 UDP socket 与
// 带批量接口的连接（跳跃聚合）用批量实现，其余退回上游逐包实现。
func newServerSalamanderConn(conn net.PacketConn, password []byte) net.PacketConn {
	under, ok := batchUnder(conn)
	if !ok {
		return NewSalamanderConn(conn, password)
	}
	return newBatchObfsConn(under, newSalamanderObfs(password))
}

// newServerObfs2Conn 同上，混淆换成 HY3 的 obfs2。
func newServerObfs2Conn(conn net.PacketConn, obfs *obfs2Obfs) net.PacketConn {
	under, ok := batchUnder(conn)
	if !ok {
		return hy3wire.NewObfs2Conn(conn, obfs.codec, obfs.replay)
	}
	return newBatchObfsConn(under, obfs)
}

// salamanderObfs 是 Salamander 的 packetObfs 实现（盐 8 字节 + blake2b 密钥流异或）。
type salamanderObfs struct {
	password []byte
	// readKey 只在收方向用；quic-go 只有一个收包 goroutine。
	readKey []byte
}

func newSalamanderObfs(password []byte) *salamanderObfs {
	return &salamanderObfs{password: password, readKey: make([]byte, 0, len(password)+salamanderSaltLen)}
}

func (*salamanderObfs) segmentOverhead() int { return salamanderSaltLen }
func (*salamanderObfs) maxOverhead() int     { return salamanderSaltLen }
func (*salamanderObfs) randSize() int        { return salamanderSaltLen }

// salamanderKey 算 blake2b(password ‖ salt)。scratch 至少能装下两者。
func salamanderKey(scratch, password, salt []byte) [blake2b.Size256]byte {
	scratch = append(append(scratch[:0], password...), salt...)
	return blake2b.Sum256(scratch)
}

// salamanderXOR 把 src 按 key 循环异或进 dst（dst 与 src 可以是同一缓冲里错开
// salamanderSaltLen 的两段，所以按 32 字节一块先拷出再异或）。
func salamanderXOR(dst, src []byte, key *[blake2b.Size256]byte) {
	var block [blake2b.Size256]byte
	for off := 0; off < len(src); off += blake2b.Size256 {
		end := min(off+blake2b.Size256, len(src))
		n := copy(block[:], src[off:end])
		subtle.XORBytes(dst[off:end], block[:n], key[:n])
	}
}

// open 原地去盐解混淆，返回明文长度。不超过盐长的包原样交给 quic-go
// （与上游 ReadFrom 相同，quic-go 会当坏包丢掉）。
func (s *salamanderObfs) open(p []byte) int {
	if len(p) <= salamanderSaltLen {
		return len(p)
	}
	key := salamanderKey(s.readKey, s.password, p[:salamanderSaltLen])
	salamanderXOR(p, p[salamanderSaltLen:], &key)
	return len(p) - salamanderSaltLen
}

func (s *salamanderObfs) seal(dst, src, rnd []byte, _ bool) int {
	var scratchArray [128]byte
	scratch := scratchArray[:0]
	if len(s.password)+salamanderSaltLen > len(scratchArray) {
		scratch = make([]byte, 0, len(s.password)+salamanderSaltLen)
	}
	salt := dst[:salamanderSaltLen]
	copy(salt, rnd[:salamanderSaltLen])
	key := salamanderKey(scratch, s.password, salt)
	salamanderXOR(dst[salamanderSaltLen:], src, &key)
	return salamanderSaltLen + len(src)
}

// openPacket 解一个包；解不开的返回 0（quic-go 当空包丢）。
func (c *batchObfsConn) openPacket(p []byte) int {
	return max(c.obfs.open(p), 0)
}

func (c *batchObfsConn) ReadBatch(ms []ipv4.Message, flags int) (int, error) {
	n, err := c.conn.ReadBatch(ms, flags)
	for i := 0; i < n; i++ {
		ms[i].N = c.openPacket(ms[i].Buffers[0][:ms[i].N])
	}
	return n, err
}

func (c *batchObfsConn) ReadMsgUDP(b, oob []byte) (n, oobn, flags int, addr *net.UDPAddr, err error) {
	n, oobn, flags, addr, err = c.conn.ReadMsgUDP(b, oob)
	if err == nil {
		n = c.openPacket(b[:n])
	}
	return
}

func (c *batchObfsConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.conn.ReadFrom(p)
	if err == nil {
		n = c.openPacket(p[:n])
	}
	return n, addr, err
}

// udpSegmentOffset 找出 oob 里 UDP_SEGMENT 的数据位置与段长；没有返回 -1。
func udpSegmentOffset(oob []byte) (int, int) {
	for off := 0; off+syscall.CmsgLen(0) <= len(oob); {
		header := (*syscall.Cmsghdr)(unsafe.Pointer(&oob[off]))
		length := int(header.Len)
		if length < syscall.CmsgLen(0) || off+length > len(oob) {
			return -1, 0
		}
		data := off + syscall.CmsgLen(0)
		if header.Level == syscall.IPPROTO_UDP && header.Type == udpSegmentOption && length >= syscall.CmsgLen(2) {
			return data, int(binary.NativeEndian.Uint16(oob[data:]))
		}
		off += syscall.CmsgSpace(length - syscall.CmsgLen(0))
	}
	return -1, 0
}

func (c *batchObfsConn) WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (int, int, error) {
	segment := len(b)
	offset, size := udpSegmentOffset(oob)
	if offset >= 0 && size > 0 && size < len(b) {
		segment = size
	}
	count := (len(b) + segment - 1) / segment
	gso := count > 1
	pooled := c.writeBuffers.Get().(*[]byte)
	defer c.writeBuffers.Put(pooled)
	total := len(b) + count*c.obfs.maxOverhead()
	// 一次取够所有段的随机数（盐 / nonce / 补长），避免逐段一次 getrandom。随机数放在
	// 池化缓冲的尾部：栈上数组经接口方法 seal 传出会逃逸，每包多一次 2KB 堆分配
	// （11-14 闸门测出开混淆时每条空闲连接 RSS +15%）。
	rs := c.obfs.randSize()
	need := total + count*rs
	if cap(*pooled) < need {
		*pooled = make([]byte, need)
	}
	out := (*pooled)[:total]
	rnd := (*pooled)[total:need]
	if _, err := rand.Read(rnd); err != nil {
		return 0, 0, err
	}
	start := 0
	for i := 0; i < count; i++ {
		part := b[i*segment : min((i+1)*segment, len(b))]
		// GSO 的段要等长（最后一段可以短），只有单包才补长。
		start += c.obfs.seal(out[start:], part, rnd[i*rs:(i+1)*rs], !gso)
	}
	if offset >= 0 && gso {
		// 段长随封装变长：改写 UDP_SEGMENT（在 oob 的副本上改，不动 quic-go 的缓冲）。
		rewritten := append([]byte(nil), oob...)
		binary.NativeEndian.PutUint16(rewritten[offset:], uint16(segment+c.obfs.segmentOverhead()))
		oob = rewritten
	}
	_, oobn, err := c.conn.WriteMsgUDP(out[:start], oob, addr)
	if err != nil {
		return 0, oobn, err
	}
	return len(b), oobn, nil
}

func (c *batchObfsConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	udpAddr, ok := addr.(*net.UDPAddr)
	if !ok {
		resolved, err := net.ResolveUDPAddr("udp", addr.String())
		if err != nil {
			return 0, err
		}
		udpAddr = resolved
	}
	n, _, err := c.WriteMsgUDP(p, nil, udpAddr)
	return n, err
}

func (c *batchObfsConn) SyscallConn() (syscall.RawConn, error) { return c.conn.SyscallConn() }
func (c *batchObfsConn) SetReadBuffer(bytes int) error         { return c.conn.SetReadBuffer(bytes) }
func (c *batchObfsConn) SetWriteBuffer(bytes int) error        { return c.conn.SetWriteBuffer(bytes) }
func (c *batchObfsConn) LocalAddr() net.Addr                   { return c.conn.LocalAddr() }
func (c *batchObfsConn) Close() error                          { return c.conn.Close() }
func (c *batchObfsConn) SetDeadline(t time.Time) error         { return c.conn.SetDeadline(t) }
func (c *batchObfsConn) SetReadDeadline(t time.Time) error     { return c.conn.SetReadDeadline(t) }
func (c *batchObfsConn) SetWriteDeadline(t time.Time) error    { return c.conn.SetWriteDeadline(t) }
