package service

// 后台「IP 情报」页的排行：窗口内被封次数最多的来源、命中防御事件最多的来源。只读，不新增表。
// 两张榜各取前 ipIntelTopLimit 个，再一次查询补齐每个来源的事件、丢弃、服务器数、最近出现与是否正被封。

import (
	"context"
	"net/netip"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const ipIntelTopLimit = 10

// IPIntelTopEntry 是排行里的一个来源。
type IPIntelTopEntry struct {
	Prefix    string
	Net       NetInfo
	Owner     string
	OwnerFrom string
	Bans      int64 // 窗口内被封次数（封禁前缀覆盖到它的都算）
	Events    int64 // 窗口内命中防御的事件数
	Throttled int64 // 其中被节点降级或拖延（L2 以上）的事件数
	Servers   int64
	LastSeen  *time.Time
	Live      bool // 此刻正被封
}

// IPIntelTopView 是排行页的数据：两张榜各一份，前端切口径不再请求。
type IPIntelTopView struct {
	GeneratedAt time.Time
	Days        int
	ByBans      []IPIntelTopEntry
	ByEvents    []IPIntelTopEntry
}

// IPIntelTop 读排行。days 取 7 或 30，窗口口径同 IPIntelSummary（北京时间的整天，含今天）。
func (s *Service) IPIntelTop(ctx context.Context, days int) (IPIntelTopView, error) {
	if days != 7 && days != 30 {
		return IPIntelTopView{}, errs.Invalid(map[string]string{"days": "只能是 7 或 30"})
	}
	now := s.ipIntelNow()
	since := ipIntelDayStart(now).AddDate(0, 0, -(days - 1))
	out := IPIntelTopView{GeneratedAt: now, Days: days, ByBans: []IPIntelTopEntry{}, ByEvents: []IPIntelTopEntry{}}

	banRows, err := s.repo.IPIntelTopBans(ctx, since, ipIntelTopLimit)
	if err != nil {
		return out, err
	}
	evRows, err := s.repo.IPIntelTopEvents(ctx, since, ipIntelTopLimit)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	prefixes := make([]string, 0, len(banRows)+len(evRows))
	for _, rows := range [][]repo.IPIntelTopRow{banRows, evRows} {
		for _, r := range rows {
			if !seen[r.Prefix] {
				seen[r.Prefix] = true
				prefixes = append(prefixes, r.Prefix)
			}
		}
	}
	det, err := s.repo.IPIntelTopDetail(ctx, prefixes, since, now)
	if err != nil {
		return out, err
	}
	byPrefix := make(map[string]IPIntelTopEntry, len(det))
	for _, d := range det {
		e := IPIntelTopEntry{Prefix: d.Prefix, Events: d.Events, Throttled: d.Throttled, Servers: d.Servers, LastSeen: utcTimePtr(d.LastSeen), Bans: d.Bans, Live: d.Live}
		if p, err := netip.ParsePrefix(d.Prefix); err == nil {
			addr := p.Addr()
			if s.class != nil {
				e.Net = netInfo(s.class.ClassifySource(ctx, addr))
			}
			e.Owner, e.OwnerFrom = s.ipIntelOwner(addr)
		}
		if e.Net.Kind == "" {
			e.Net.Kind = "unknown"
		}
		byPrefix[d.Prefix] = e
	}
	for _, r := range banRows {
		if e, ok := byPrefix[r.Prefix]; ok {
			e.Bans = r.N // 按封禁前缀自己的次数排序，显示同一个数
			out.ByBans = append(out.ByBans, e)
		}
	}
	for _, r := range evRows {
		if e, ok := byPrefix[r.Prefix]; ok {
			out.ByEvents = append(out.ByEvents, e)
		}
	}
	return out, nil
}
