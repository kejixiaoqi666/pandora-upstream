package kernel

import (
	"context"
	"net"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
)

// UDP 的按需嗅探：与 sniffConn 同一思路（见 sniff_conn.go 文件头），数据面在规则用得上时交给入站一个
// sniffPacketConn，先攒客户端发出的头几个包认 QUIC Initial 里的 SNI，再按结果选出站、建上游，
// 把攒的包按原目标原样发出去。第一个包不是 QUIC 就立即建上游（DNS、游戏等几乎不多等）；
// ClientHello 跨包时最多等嗅探超时。嗅探结果只用于选出站和访问留证，不改发包目标。
//
// WriteTo 从不等建上游：SS 的读循环是整个入站共用的，一个会话的中转握手慢不能卡住别的用户。下结论后
// 建上游另起 goroutine；建好之前到的包有界排队（sniffQueueMax、sniffQueueBytes），满了丢（UDP 允许丢包），
// 建好后排队的包先按顺序发出，再转为直接发送。建上游失败由之后的读写报出来。上限按定下来之前累计排过的包算，
// 排空不清零：客户端发得比上游写得快时，排空、再排满不能一直循环下去，会话总能定下来。
//
// 计费：调用方按 WriteTo 的返回值记上行。攒下、排队、交给解析 goroutine 的包这时还没发出去，WriteTo 返回 0；
// 等 connect、resolveAndWrite 真写出去了，按上游收下的字节经 billUplink 登记的回调记到调用方的会话上（没登记的
// 调用方自己按负载长度计，不在乎返回值）。丢掉的包不计，发出去的照实计：不多扣、也不白给。
//
// 域名目标要按选中的那个出站解析（直连按 domain_strategy、中转原样交给远端，见 resolveUDPAddr），可没定下来前
// 出站还没选：resolveUDPAddr 遇到没定下来的包装把域名原样交来，由包装在建好上游后对真上游解析（connect 里，
// 不在调用方的读循环里）并缓存一份。定下来以后调用方缓存着的域名目标照样会写进来：命中缓存直接发，没命中时
// 另起 goroutine 解析后发这一包，同一时刻只解一个、解析期间别的包丢掉，与 SS 的读循环同一做法。

// sniffMaxPackets 是 UDP 嗅探最多攒的包数：ClientHello 再大也装得进几个 Initial，再多不是正常的首批。
const sniffMaxPackets = 8

// 建上游期间排队的上限（含嗅探时攒下的包）。
const (
	sniffQueueMax   = 2 * sniffMaxPackets
	sniffQueueBytes = 64 << 10
)

type sniffPacket struct {
	b    []byte
	addr net.Addr
}

// sniffPacketConn 是 UDP 的嗅探包装。
type sniffPacketConn struct {
	sniffGate[net.PacketConn]
	meta route.Meta
	// listen 按补全后的 meta 选出站、建 UDP 上游（数据面传进来，访问留证也在里面记），交回那次分流的解析（没解析为 nil）。
	listen func(context.Context, route.Meta) (net.PacketConn, *outbound.Routed, error)
	// 以下由 mu 保护。sniffer 只在攒数据时用；pending 是攒下与建上游期间排队的包，建好后发出。
	sniffer sniff.QUICSniffer
	pending []sniffPacket
	// queued、queuedBytes 是定下来之前累计排过的包数与字节（排空不清零，见文件头）。
	queued, queuedBytes int
	// bill 把攒下、排队的包真写出去的字节记到调用方的上行计数（billUplink）；nil 表示调用方不按返回值计。
	bill func(int64)
	// routed 是建上游时用的（嗅探补全后的）meta，mu 保护，建上游前写好；via 是 listen 交回的那次分流的解析，建好后写。
	routed route.Meta
	via    *outbound.Routed
	// 域名目标在真上游上的解析结果（见文件头），mu 保护：rlast 解析成 raddr，在 rat 时解析；resolving 表示正在解。
	rlast     M.Socksaddr
	raddr     net.Addr
	rat       time.Time
	resolving bool
}

func newSniffPacketConn(ctx context.Context, meta route.Meta, listen func(context.Context, route.Meta) (net.PacketConn, *outbound.Routed, error)) *sniffPacketConn {
	c := &sniffPacketConn{meta: meta, listen: listen}
	c.start(ctx, c.onTimeout)
	return c
}

func (c *sniffPacketConn) onTimeout() {
	c.mu.Lock()
	if !c.claim() {
		c.mu.Unlock()
		return
	}
	r := c.sniffer.Result()
	c.mu.Unlock()
	c.connect(r)
}

// takePending 取走攒的包，调用方持有 mu。
func (c *sniffPacketConn) takePending() []sniffPacket {
	pkts := c.pending
	c.pending = nil
	return pkts
}

// connect 按嗅探结果建上游，把排队的包按原目标、按顺序发出去，记下结果。在计时器或单独的 goroutine 里跑，
// 不在 WriteTo 的调用方里。单包发送失败（目标不可达、私网拦截等）不影响会话，与直接转发时一样只丢那个包。
func (c *sniffPacketConn) connect(r sniff.Result) {
	meta := sniffedMeta(c.meta, r)
	c.mu.Lock()
	c.routed = meta
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	up, via, err := c.listen(ctx, meta)
	cancel()
	c.mu.Lock()
	c.via = via
	c.mu.Unlock()
	if err == nil {
		err = c.attach(up) // 挂上之后 Close 能打断发排队的包
	}
	if err != nil {
		_ = c.settle(up, err)
		return
	}
	for {
		c.mu.Lock()
		pkts := c.takePending()
		if len(pkts) == 0 { // 排空与定下来在同一把锁里：之后的 WriteTo 直接发，不会插到排队的包前面
			_ = c.settleLocked(up, nil)
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		for _, p := range pkts {
			if addr, err := c.target(up, p.addr); err == nil {
				n, _ := up.WriteTo(p.b, addr)
				c.billed(n)
			}
		}
	}
}

// pendingFqdn 报告 addr 是不是 resolveUDPAddr 原样交来、还没解析的域名目标。
func pendingFqdn(addr net.Addr) (M.Socksaddr, bool) {
	dest, ok := addr.(M.Socksaddr)
	return dest, ok && !dest.IsIP() && dest.Fqdn != ""
}

// cachedLocked 返回 dest 在真上游上缓存的解析结果，调用方持有 mu。
func (c *sniffPacketConn) cachedLocked(dest M.Socksaddr) (net.Addr, bool) {
	return c.raddr, c.raddr != nil && c.rlast == dest && time.Since(c.rat) < hy2UDPResolveTTL
}

// target 把 addr 变成真上游 up 能发的地址：域名目标按 up 所属的出站解析（会等 DNS，只在 connect 与解析用的
// goroutine 里调），其余原样。不持有 mu。
func (c *sniffPacketConn) target(up net.PacketConn, addr net.Addr) (net.Addr, error) {
	dest, ok := pendingFqdn(addr)
	if !ok {
		return addr, nil
	}
	c.mu.Lock()
	cached, hit := c.cachedLocked(dest)
	c.mu.Unlock()
	if hit {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	defer cancel()
	resolved, err := resolveUDPAddr(ctx, up, dest)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.rlast, c.raddr, c.rat = dest, resolved, time.Now()
	c.mu.Unlock()
	return resolved, nil
}

// queue 把包复制进 pending，调用方持有 mu。
func (c *sniffPacketConn) queue(p []byte, addr net.Addr) {
	c.pending = append(c.pending, sniffPacket{b: append([]byte(nil), p...), addr: addr})
	c.queued++
	c.queuedBytes += len(p)
}

// WriteTo 不等建上游（见文件头）：攒数据、排队、丢包都在锁里当场办完。
//
// 返回值是这次真写给上游的字节数。攒下、排队、交给解析 goroutine 的包这会儿还没发出去，之后可能发出、也可能被丢
// （队列满、建上游失败、解析失败、连接关了），返回 0；真发出去的由 billed 补记（见文件头「计费」）。
func (c *sniffPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	switch c.state {
	case sniffPending:
		c.queue(p, addr)
		r, done := c.sniffer.Add(p)
		if done || c.queued >= sniffMaxPackets || c.queuedBytes >= sniff.MaxBytes {
			c.claim()
			go c.connect(r)
		}
		c.mu.Unlock()
		return 0, nil
	case sniffDialing:
		if c.queued < sniffQueueMax && c.queuedBytes+len(p) <= sniffQueueBytes {
			c.queue(p, addr)
		}
		c.mu.Unlock()
		return 0, nil
	}
	up, err := c.up, c.err
	if dest, ok := pendingFqdn(addr); ok && err == nil {
		cached, hit := c.cachedLocked(dest)
		if !hit {
			// 没命中缓存：解析另起 goroutine，不让调用方（SS 是所有用户共用的读循环）等 DNS；见文件头。
			if !c.resolving {
				c.resolving = true
				go c.resolveAndWrite(up, append([]byte(nil), p...), addr)
			}
			c.mu.Unlock()
			return 0, nil
		}
		addr = cached
	}
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return up.WriteTo(p, addr)
}

// resolveAndWrite 在真上游上解析 addr 并发出 p（WriteTo 没命中缓存时另起的 goroutine）。
func (c *sniffPacketConn) resolveAndWrite(up net.PacketConn, p []byte, addr net.Addr) {
	resolved, err := c.target(up, addr)
	c.mu.Lock()
	c.resolving = false
	c.mu.Unlock()
	if err == nil {
		n, _ := up.WriteTo(p, resolved)
		c.billed(n)
	}
}

// billUplink 登记嗅探包装补记上行的回调：攒下、排队的包真写出去以后，按上游收下的字节调 bill（见文件头「计费」）。
// 按 WriteTo 返回值计上行的调用方要在 ListenUDP 之后、第一次 WriteTo 之前调；上游不是嗅探包装时什么都不做。
func billUplink(conn net.PacketConn, bill func(int64)) {
	if c, ok := conn.(uplinkBiller); ok {
		c.SetUplinkBill(bill)
	}
}

// uplinkBiller 是嗅探包装登记补记回调的口子。kernel 外的入站（core/mieru 不能 import kernel）按这个方法集断言后登记，
// 与 billUplink 同一口径。
type uplinkBiller interface{ SetUplinkBill(bill func(int64)) }

// SetUplinkBill 见 billUplink。
func (c *sniffPacketConn) SetUplinkBill(bill func(int64)) {
	c.mu.Lock()
	c.bill = bill
	c.mu.Unlock()
}

// billed 把 connect、resolveAndWrite 真写出去的 n 字节记到调用方（WriteTo 当时返回了 0）。
func (c *sniffPacketConn) billed(n int) {
	c.mu.Lock()
	bill := c.bill
	c.mu.Unlock()
	if n > 0 && bill != nil {
		bill(int64(n))
	}
}

// ReadFrom 等上游定下来再读；截止时间与 Close 立即打断（转发收尾靠设截止时间打断读）。
func (c *sniffPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	up, err := c.await(false)
	if err != nil {
		return 0, nil, err
	}
	return up.ReadFrom(p)
}

// routedMeta 返回建上游时用的 meta 与那次分流的解析；上游还没定下来或没建成时 ok 为假。会话的逐包路由复查按它们
// 查会话的出站（带着 via 不再问 DNS），之后发往首包目标的包也带 via（嗅探前那份是按没嗅探的 meta 判的）。
func (c *sniffPacketConn) routedMeta() (route.Meta, *outbound.Routed, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.routed, c.via, c.state == sniffSettled && c.err == nil
}

// settledUpstream 返回定下来的上游；还在嗅探时返回 nil（hy2 / TUIC 上行据此换成真上游的批量发送）。
func (c *sniffPacketConn) settledUpstream() net.PacketConn {
	if up, ok := c.settled(); ok {
		return up
	}
	return nil
}

func (c *sniffPacketConn) Close() error {
	return c.close(func() { c.pending = nil })
}

func (c *sniffPacketConn) LocalAddr() net.Addr {
	if up, ok := c.settled(); ok {
		return up.LocalAddr()
	}
	return &net.UDPAddr{IP: net.IPv4zero} // 同 sniffConn.LocalAddr：未指定地址，不给空 IP
}

var _ net.PacketConn = (*sniffPacketConn)(nil)
