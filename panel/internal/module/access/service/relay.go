package service

import (
	"github.com/aegispanel/aegis/internal/module/access/repo"

	"context"
	"net/netip"
	"sync"
	"time"
)

// 自家中转合并（用户 2026-11-22 定）：经我们自己的中转 / 入口 / CDN 进来的连接，节点看到的来源是中转机地址，
// 不是用户；日抛机一天换很多个，逐个地址存只会让 access_daily 行数膨胀、徒增存储写入。
// 这些桶入账时把来源换成占位地址 RelaySrc 并进同一行；连接数、失败数、活跃分钟照加，不丢，也不判断谁是用户。

// RelaySrc 是「自家中转」的占位来源地址（0.0.0.0），读出时前端显示成「自家中转」。
var RelaySrc = netip.IPv4Unspecified()

const (
	// relayMinUsers 是自动判定中转的阈值：同一份上报里，一个来源地址服务了这么多个不同账号，按中转处理。
	// 沿用总分榜里「被 ≥20 个用户当来源的入口」的口径。
	relayMinUsers = 20
	// ownCacheTTL、ownCacheMax：登记查询（读库）结果的进程内缓存，免得每份上报对每个来源地址各查一次。
	ownCacheTTL = 5 * time.Minute
	ownCacheMax = 50000
)

// OwnAddr 回答一批地址里哪些是自家服务器或标成「自己的机器」的网段（security 模块实现）；结果里只有自家的那些。
// 一批一次：一份上报能带几千个不同的来源，逐个问就是几千趟读库，还排在这条会话的心跳和流量上报前面。
// 可选：没注入就只靠自动判定。
type OwnAddr interface {
	OwnAddrs(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]bool, error)
}

// UseOwnAddr 只在启动装配时调用（不并发安全）。
func (s *Service) UseOwnAddr(o OwnAddr) { s.own = o }

type ownEntry struct {
	own bool
	at  time.Time
}

// ownCache 缓存登记查询结果；满了就整个清掉重来（简单、有界）。
type ownCache struct {
	mu sync.Mutex
	m  map[netip.Addr]ownEntry
}

func (c *ownCache) get(a netip.Addr, now time.Time) (own, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.m[a]
	if !found || now.Sub(e.at) > ownCacheTTL {
		return false, false
	}
	return e.own, true
}

func (c *ownCache) put(a netip.Addr, own bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= ownCacheMax {
		c.m = map[netip.Addr]ownEntry{}
	}
	c.m[a] = ownEntry{own: own, at: now}
}

// ownAmong 从一批地址里挑出登记在册的自家地址：先看缓存，没缓存的合成一次查询。
// 查询出错按「都不是」处理（宁可多存一行，不把真用户来源误并），出错不缓存。
func (s *Service) ownAmong(ctx context.Context, addrs []netip.Addr) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	if s.own == nil || len(addrs) == 0 {
		return out
	}
	now := s.now()
	var ask []netip.Addr
	for _, a := range addrs {
		own, ok := s.ownCache.get(a, now)
		switch {
		case !ok:
			ask = append(ask, a)
		case own:
			out[a] = true
		}
	}
	if len(ask) == 0 {
		return out
	}
	found, err := s.own.OwnAddrs(ctx, ask)
	if err != nil {
		return out
	}
	for _, a := range ask {
		s.ownCache.put(a, found[a], now)
		if found[a] {
			out[a] = true
		}
	}
	return out
}

// relaySet 找出这份上报里属于自家中转的来源：同一份里服务了 ≥relayMinUsers 个账号的地址，加上登记在册的自家地址。
func (s *Service) relaySet(ctx context.Context, r Report) map[netip.Addr]bool {
	users := map[netip.Addr]map[int64]struct{}{}
	for _, w := range r.Windows {
		for _, b := range w.Buckets {
			if !b.Src.IsValid() || b.NodeUID <= 0 {
				continue
			}
			a := srcAddr(b.Src)
			m := users[a]
			if m == nil {
				m = map[int64]struct{}{}
				users[a] = m
			}
			m[b.NodeUID] = struct{}{}
		}
	}
	out := map[netip.Addr]bool{}
	var rest []netip.Addr
	for a, m := range users {
		if len(m) >= relayMinUsers {
			out[a] = true
			continue
		}
		rest = append(rest, a)
	}
	for a := range s.ownAmong(ctx, rest) {
		out[a] = true
	}
	return out
}

// relayKey 是中转 IP 日汇总的键（服务器在一次入账里是固定的）。
type relayKey struct {
	day string
	src string
}

// addRelay 把一个已整理好的桶累加进中转 IP 的日汇总：只留连接数、失败数、首末时间和活跃分钟，不带账号、目标、端口。
func addRelay(rows map[relayKey]*repo.RelayRow, marks map[relayKey]*bitmap, src netip.Addr, row repo.DailyRow) {
	k := relayKey{row.Day, srcAddr(src).String()}
	if marks[k] == nil {
		marks[k] = &bitmap{}
	}
	marks[k].markBucket(row.Day, row.FirstAt, row.LastAt)
	have := rows[k]
	if have == nil {
		rows[k] = &repo.RelayRow{Day: row.Day, Src: k.src, Conns: row.Conns, Fail: row.Fail, FirstAt: row.FirstAt, LastAt: row.LastAt}
		return
	}
	have.Conns += row.Conns
	have.Fail += row.Fail
	if row.FirstAt.Before(have.FirstAt) {
		have.FirstAt = row.FirstAt
	}
	if row.LastAt.After(have.LastAt) {
		have.LastAt = row.LastAt
	}
}

// relayList 取出累加好的中转 IP 日汇总，补上活跃分钟列表。
func relayList(rows map[relayKey]*repo.RelayRow, marks map[relayKey]*bitmap) []repo.RelayRow {
	out := make([]repo.RelayRow, 0, len(rows))
	for k, r := range rows {
		r.Minutes = marks[k].list()
		out = append(out, *r)
	}
	return out
}
