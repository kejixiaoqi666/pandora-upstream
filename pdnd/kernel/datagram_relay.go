package kernel

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/internal/udprecv"

	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"golang.org/x/time/rate"
)

// hy2 / TUIC UDP 会话的上下行循环，空闲时不常驻收发缓冲（10-09 vpcnode2 缺陷 1）。
//
// 原先每个会话一建好就各自分配下行 32×64KB、上行 32×16KB 的批量缓冲，共约 2.6MB，
// 一直占到会话结束；每用户 1024 个会话就是约 2.6GB。现在：
//   - 下行（datagram_downlink.go）：空闲时等 socket 可读、不占缓冲，可读了才借
//     收包缓冲（internal/udprecv）；包来得密时转为持有小组阻塞读，一段时间没包再
//     还回去；
//   - 上行：零拷贝地等会话队列里的第一条（WaitReadPacket 直接交出消息自己的缓冲），
//     要凑批时才借缓冲取走积压的消息，发完即还（hy2UplinkUDP）。
//
// 缓冲从存货表借还（datagram_stock.go）。借来的缓冲同一时刻只被一个会话用：
// 下行写回客户端时 WritePacket 同步编码并复制（nativewire 的 SendDatagram 自带
// 复制），上行在 flush 返回后才归还，归还后不再有引用。借出的总量随「同时在收发
// 的会话数」走，而不是随会话总数走。

// hy2UDPMaxDatagram 是一个 UDP 数据报的最大长度（含余量），收包缓冲按它分配，
// 不截断任何合法数据报。
const hy2UDPMaxDatagram = 64 << 10

// hy2DownlinkProbeBatch 是下行小组的包数：零星流量（DNS、游戏、语音）一次醒来
// 多是一两包，2 包的小组收不满即视为收空，不必再多一次落空的收包；热态持有、
// 卡在写回时也只占 128KB。
const hy2DownlinkProbeBatch = 2

// newHy2DownlinkBatch 建下行一次收包用的一组：size 条 64KB 缓冲共用一块内存。
func newHy2DownlinkBatch(size int) *udprecv.Batch {
	slab := make([]byte, size*hy2UDPMaxDatagram)
	bufs := make([][]byte, size)
	for i := range bufs {
		bufs[i] = slab[i*hy2UDPMaxDatagram : (i+1)*hy2UDPMaxDatagram : (i+1)*hy2UDPMaxDatagram]
	}
	return udprecv.NewBatch(bufs)
}

// hy2UplinkBatch 是上行凑批时取积压消息用的缓冲（首包之外最多 31 条），用到
// 第几条才分配第几条。
type hy2UplinkBatch struct {
	buffers [hy2UDPBatch - 1]*buf.Buffer
}

// guard 逐包复查路由（nil 不查）：发往与会话出站不一致的目标的包在 writer.add 里丢弃。
func hy2UplinkUDP(ctx context.Context, conn N.PacketConn, upstream hy2UDPUpstream, fallback M.Socksaddr, guard *udpRouteGuard, limiter *rate.Limiter, up *atomic.Int64) {
	tryReader, _ := conn.(hy2PacketTryReader)
	waiter, _ := conn.(N.PacketReadWaiter)
	if waiter != nil && waiter.InitializeReadWaiter(N.ReadWaitOptions{}) {
		// 要求调用方复制的实现不走零拷贝。
		waiter = nil
	}
	writer := newHy2BatchWriter(upstream.conn, upstream.batch)
	writer.guard = guard
	// 上游还在嗅探（sniff_packet.go）时逐包写给包装；定下来后换成真上游的批量发送。
	sniffing, _ := upstream.conn.(*sniffPacketConn)
	resolver := &hy2UDPResolver{ctx: ctx, upstream: upstream.conn}
	for {
		first, destination, err := hy2ReadUplinkPacket(conn, waiter)
		if err != nil {
			return
		}
		if sniffing != nil {
			if real := sniffing.settledUpstream(); real != nil {
				settled := newHy2UDPUpstream(real)
				writer = newHy2BatchWriter(settled.conn, settled.batch)
				writer.guard = guard
				// 嗅探期间缓存的是原样的域名（resolveUDPAddr），换成真上游后按它重新解析。
				resolver = &hy2UDPResolver{ctx: ctx, upstream: real}
				sniffing = nil
			}
		}
		writer.reset()
		writer.add(resolver, first.Bytes(), destination, fallback)
		var batch *hy2UplinkBatch
		if tryReader != nil {
			batch = hy2UplinkBatchStock.get()
			for i, buffer := range batch.buffers {
				if buffer == nil {
					buffer = buf.NewPacket()
					batch.buffers[i] = buffer
				}
				buffer.Reset()
				destination, ok := tryReader.TryReadPacket(buffer)
				if !ok {
					break
				}
				writer.add(resolver, buffer.Bytes(), destination, fallback)
			}
		}
		// 上行按用户桶放行或丢弃，不阻塞：与 SS 的 UDP 同一做法（udpUplinkMaxDebt）。阻塞等令牌
		// 的话，客户端把上行打满就能把共用的桶吃光，下行一个字节也拿不到、上游 socket 溢出丢包；
		// 这里让超出的上行在入口就丢，下行（WaitN）照常分到令牌。
		if !hy2AllowUplink(limiter, writer.pendingBytes()) {
			first.Release()
			if batch != nil {
				hy2UplinkBatchStock.put(batch)
			}
			continue
		}
		written, err := writer.flush()
		// flush 之后 writer 里的负载切片不再被用到，缓冲可以归还。
		first.Release()
		if batch != nil {
			hy2UplinkBatchStock.put(batch)
		}
		if written > 0 {
			up.Add(written)
		}
		if err != nil {
			return
		}
	}
}

// hy2ReadUplinkPacket 阻塞读会话的下一条上行消息。会话连接支持等待读时直接拿
// 消息自己的缓冲（零拷贝，等待期间不占缓冲）；否则借一个包缓冲读进来。返回的
// 缓冲由调用方 Release。
func hy2ReadUplinkPacket(conn N.PacketConn, waiter N.PacketReadWaiter) (*buf.Buffer, M.Socksaddr, error) {
	if waiter != nil {
		return waiter.WaitReadPacket()
	}
	buffer := buf.NewPacket()
	destination, err := conn.ReadPacket(buffer)
	if err != nil {
		buffer.Release()
		return nil, M.Socksaddr{}, err
	}
	return buffer, destination, nil
}

// hy2WriteDownlink 把一个上游包写回客户端。WritePacket 同步完成编码与复制，
// 返回后 payload 可以复用（也可以还回空闲表给别的会话用），不必逐包另拷一份。
// limiter 非空时先按包长取令牌（用户桶；SS 的 UDP 经 ssUDPClientWriter 自己限，传 nil）。
func hy2WriteDownlink(ctx context.Context, conn N.PacketConn, payload []byte, source M.Socksaddr, limiter *rate.Limiter, down *atomic.Int64) bool {
	if !hy2WaitTokens(ctx, limiter, len(payload)) {
		return false
	}
	if err := conn.WritePacket(buf.As(payload), source); err != nil {
		return false
	}
	down.Add(int64(len(payload)))
	return true
}

// udpUplinkMaxDebt 是 UDP 上行包最多能预支多长时间的令牌（hy2 / TUIC 与 SS 的 UDP 共用）。
// 同一用户的 TCP 与 UDP 下行在同一个桶上 WaitN（先预支、桶变负数再睡），下行跑满时桶一直在
// 0 以下：上行若要求桶里先有现成令牌就几乎全丢。预支不超过这个时长就记债立即放行（等待摊给
// WaitN 那一边，总速率仍受限），超过才丢。
const udpUplinkMaxDebt = 50 * time.Millisecond

// hy2AllowUplink 按用户桶给 n 字节上行放行或丢弃，不阻塞；limiter 为空直接放行。
func hy2AllowUplink(limiter *rate.Limiter, n int) bool {
	if limiter == nil || n <= 0 {
		return true
	}
	now := time.Now()
	r := limiter.ReserveN(now, n)
	if !r.OK() {
		return false
	}
	if r.DelayFrom(now) > udpUplinkMaxDebt {
		r.CancelAt(now)
		return false
	}
	return true
}

// hy2WaitTokens 等到用户桶里有 n 字节的令牌（下行用）；limiter 为空直接放行。一次最多等桶容量
// 那么多（WaitN 要的比桶大会直接报错而不是等），所以按桶容量分段等。ctx 结束返回 false。
func hy2WaitTokens(ctx context.Context, limiter *rate.Limiter, n int) bool {
	if limiter == nil || n <= 0 {
		return true
	}
	burst := limiter.Burst()
	for n > 0 {
		step := min(n, burst)
		if err := limiter.WaitN(ctx, step); err != nil {
			return false
		}
		n -= step
	}
	return true
}
