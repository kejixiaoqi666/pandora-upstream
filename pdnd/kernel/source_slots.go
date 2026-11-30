package kernel

import (
	"container/list"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
)

// sourceSlots 是一组「在占名额的连接」的名册，按登记先后排队，另按来源分队；
// 全局与同源各有上限，满了踢最老的。现在两处用：认证失败后的排空（drains），
// 以及 fless、HY3 tcp-fallback 认证完成之前的连接（各入站一份）。
//
// 名额满时踢最老的、而不是拒新的：拒新的话，名额被未认证的一方占满之后别人就
// 进不来（排空这一路退回「读到固定字节数就关」、发 RST，正是排空要消掉的特征；
// 认证前这一路是正常用户连不上）。踢最老的则：新来的照样拿到名额；占名额的一方
// 得不停开新连接才能占住，而它的新连接也只是把它自己更早的连接挤掉（同源上限
// 先于全局上限生效）；正常客户端握手只要一两个往返，被踢之前早已完成、释放名额。
type sourceSlots struct {
	mu sync.Mutex
	// limits 返回全局与同源上限；任一 <= 0 时不登记（register 返回 false）。
	limits func() (all, perSource int64)
	// active 可为 nil；非 nil 时随登记与注销增减（在 mu 内）。
	active   *atomic.Int64
	all      list.List             // *slotEntry，最老的在前
	bySource map[string]*list.List // 来源 → *slotEntry，最老的在前
}

type slotEntry struct {
	conn     net.Conn
	source   string
	all      *list.Element
	bySource *list.Element
	gone     bool // 已被踢出或已注销
}

func newSourceSlots(limits func() (int64, int64), active *atomic.Int64) *sourceSlots {
	return &sourceSlots{limits: limits, active: active, bySource: make(map[string]*list.List)}
}

// fixedSlotLimits 给上限不随测试改动的名册用。
func fixedSlotLimits(all, perSource int64) func() (int64, int64) {
	return func() (int64, int64) { return all, perSource }
}

// drains 是全进程正在排空的连接（drainUntilPeerClose）的名册。
var drains = newSourceSlots(func() (int64, int64) {
	return drainMaxConcurrent.Load(), drainMaxPerSource.Load()
}, &drainActive)

// register 登记一条连接。名额满（全局或同源）时先踢最老的，被踢的连接在锁外关闭。
func (r *sourceSlots) register(conn net.Conn) (*slotEntry, bool) { return r.add(conn, true) }

// tryRegister 同 register，但满了不踢、返回 false：给认证之后仍占着名额的连接用（看不到认证结果的
// 承载层），踢最老的会踢掉正常会话。
func (r *sourceSlots) tryRegister(conn net.Conn) (*slotEntry, bool) { return r.add(conn, false) }

func (r *sourceSlots) add(conn net.Conn, evict bool) (*slotEntry, bool) {
	maxAll, maxSource := r.limits()
	if maxAll <= 0 || maxSource <= 0 {
		return nil, false
	}
	entry := &slotEntry{conn: conn, source: drainSource(conn.RemoteAddr())}
	var victims []net.Conn
	r.mu.Lock()
	queue := r.bySource[entry.source]
	if !evict && (int64(r.all.Len()) >= maxAll || (queue != nil && int64(queue.Len()) >= maxSource)) {
		r.mu.Unlock()
		return nil, false
	}
	for queue != nil && int64(queue.Len()) >= maxSource {
		victims = append(victims, r.evictLocked(queue.Front().Value.(*slotEntry)))
		queue = r.bySource[entry.source] // 踢掉本来源最后一条时队列会被删掉
	}
	for int64(r.all.Len()) >= maxAll {
		victims = append(victims, r.evictLocked(r.all.Front().Value.(*slotEntry)))
	}
	if queue = r.bySource[entry.source]; queue == nil {
		queue = list.New()
		r.bySource[entry.source] = queue
	}
	entry.all = r.all.PushBack(entry)
	entry.bySource = queue.PushBack(entry)
	if r.active != nil {
		r.active.Add(1)
	}
	r.mu.Unlock()
	for _, c := range victims {
		_ = c.Close()
	}
	return entry, true
}

// unregister 归还名额；可重复调用，已被踢的不重复计。entry 为 nil 时什么都不做。
func (r *sourceSlots) unregister(entry *slotEntry) {
	if entry == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeLocked(entry)
}

// evictLocked 把 entry 踢出名册，返回要在锁外关闭的连接。
func (r *sourceSlots) evictLocked(entry *slotEntry) net.Conn {
	r.removeLocked(entry)
	return entry.conn
}

func (r *sourceSlots) removeLocked(entry *slotEntry) {
	if entry.gone {
		return
	}
	entry.gone = true
	r.all.Remove(entry.all)
	if queue := r.bySource[entry.source]; queue != nil {
		queue.Remove(entry.bySource)
		if queue.Len() == 0 {
			delete(r.bySource, entry.source)
		}
	}
	if r.active != nil {
		r.active.Add(-1)
	}
}

// drainSource 是按来源计数的键：IPv4 取整个地址，IPv6 取 /64（一个用户
// 通常分到整段 /64，按单个地址计数挡不住）。取不到地址的归到同一个空键。
func drainSource(addr net.Addr) string {
	var ip netip.Addr
	switch a := addr.(type) {
	case *net.TCPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	case nil:
		return ""
	default:
		if ap, err := netip.ParseAddrPort(a.String()); err == nil {
			ip = ap.Addr()
		}
	}
	ip = ip.Unmap()
	switch {
	case !ip.IsValid():
		return ""
	case ip.Is4():
		return ip.String()
	default:
		prefix, _ := ip.Prefix(64)
		return prefix.String()
	}
}
