package service

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/access/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 读的上限。
const (
	// MaxQuerySpanDays 是一次查询最多覆盖的天数（含两端）。
	MaxQuerySpanDays = 31
	// MaxQueryNodeUIDs 是一次查询最多带的节点用户号数（一个账号的订阅数）。
	MaxQueryNodeUIDs = 50
	// MaxQueryOffset 防止翻页扫无界的行。
	MaxQueryOffset = 9800
	maxFilterText  = 255
)

// DailyQuery 是账号的节点访问日汇总查询。From、To 是 UTC 日期，含两端。
type DailyQuery struct {
	NodeUIDs []int64
	From, To time.Time
	// Src 是精确来源地址（可空）；Dst 是目标包含匹配（可空）。
	Src, Dst      string
	Limit, Offset int
}

// Daily 是日汇总的一行。
type Daily struct {
	ServerID    uuid.UUID
	NodeUID     int64
	Day         time.Time // UTC 零点
	Src         netip.Addr
	Inbound     string
	Dst         string
	Port        int
	Network     string
	Conns, Fail int64
	FirstAt     time.Time
	LastAt      time.Time
	// Spans 是当天（UTC）有过这条连接的分钟区间；迁移前入账的旧行为空
	Spans []Span
}

// GapDay 说明某台服务器某一天记录不完整：这一天有 Windows 个窗口少记了共 Lost 次连接。
type GapDay struct {
	ServerID uuid.UUID
	Day      time.Time
	Reason   string
	Windows  int64
	Lost     int64
}

// DailyPage 是一页结果。Gaps 覆盖整个查询范围（不分页），只含这个账号用过的服务器。
type DailyPage struct {
	Items []Daily
	Total int64
	Gaps  []GapDay
}

// ListDaily 读账号的节点访问日汇总与同范围内的缺口。参数不合规回 422。
func (s *Service) ListDaily(ctx context.Context, q DailyQuery) (DailyPage, error) {
	f, err := cleanQuery(q)
	if err != nil {
		return DailyPage{}, err
	}
	if len(f.NodeUIDs) == 0 {
		return DailyPage{Items: []Daily{}, Gaps: []GapDay{}}, nil
	}
	// 热表（最近几天逐行）与冷表（打包块）合起来排序分页：热表取到翻页所需的前 offset+limit 行，冷表在内存里解块筛选。
	hotF := f
	hotF.Offset, hotF.Limit = 0, f.Offset+f.Limit
	rows, hotTotal, err := s.repo.ListDaily(ctx, hotF)
	if err != nil {
		return DailyPage{}, err
	}
	cold, err := s.coldDaily(ctx, f)
	if err != nil {
		return DailyPage{}, err
	}
	total := hotTotal + int64(len(cold))
	if len(cold) > 0 {
		rows = append(rows, cold...)
		sortDaily(rows)
	}
	rows = rows[min(f.Offset, len(rows)):min(f.Offset+f.Limit, len(rows))]
	gaps, err := s.repo.GapsForUser(ctx, f.NodeUIDs, f.From, f.To)
	if err != nil {
		return DailyPage{}, err
	}
	page := DailyPage{Items: make([]Daily, 0, len(rows)), Total: total, Gaps: make([]GapDay, 0, len(gaps))}
	for _, r := range rows {
		day, _ := time.Parse(time.DateOnly, r.Day)
		src, _ := netip.ParseAddr(r.Src)
		page.Items = append(page.Items, Daily{
			ServerID: r.ServerID, NodeUID: r.NodeUID, Day: day, Src: src, Inbound: r.Inbound, Dst: r.Dst, Port: r.Port,
			Network: r.Network, Conns: r.Conns, Fail: r.Fail, FirstAt: r.FirstAt.UTC(), LastAt: r.LastAt.UTC(), Spans: SpansFromMinutes(r.Minutes),
		})
	}
	for _, g := range gaps {
		day, _ := time.Parse(time.DateOnly, g.Day)
		page.Gaps = append(page.Gaps, GapDay{ServerID: g.ServerID, Day: day, Reason: g.Reason, Windows: g.Windows, Lost: g.Lost})
	}
	return page, nil
}

func cleanQuery(q DailyQuery) (repo.DailyFilter, error) {
	var f repo.DailyFilter
	if len(q.NodeUIDs) > MaxQueryNodeUIDs {
		return f, errs.Invalid(map[string]string{"user": "这个账号的订阅太多，无法一次查询"})
	}
	from, to := q.From.UTC().Truncate(24*time.Hour), q.To.UTC().Truncate(24*time.Hour)
	if q.From.IsZero() || q.To.IsZero() || to.Before(from) {
		return f, errs.Invalid(map[string]string{"to": "结束日期不能早于开始日期"})
	}
	if int(to.Sub(from)/(24*time.Hour))+1 > MaxQuerySpanDays {
		return f, errs.Invalid(map[string]string{"to": "一次最多查 31 天"})
	}
	if q.Offset < 0 || q.Offset > MaxQueryOffset {
		return f, errs.Invalid(map[string]string{"offset": "最多往后翻 9800 条，请缩小日期范围或加筛选条件"})
	}
	if q.Limit < 1 || q.Limit > 200 {
		return f, errs.Invalid(map[string]string{"limit": "每页 1 到 200 条"})
	}
	src := strings.TrimSpace(q.Src)
	if src != "" {
		a, err := netip.ParseAddr(src)
		if err != nil {
			return f, errs.Invalid(map[string]string{"src": "不是有效的 IP 地址"})
		}
		src = a.Unmap().String()
	}
	dst := strings.TrimSpace(q.Dst)
	if len(dst) > maxFilterText || strings.ContainsAny(dst, "\x00\r\n") {
		return f, errs.Invalid(map[string]string{"dst": "目标筛选不合规"})
	}
	return repo.DailyFilter{
		NodeUIDs: q.NodeUIDs, From: from.Format(time.DateOnly), To: to.Format(time.DateOnly),
		Src: src, Dst: dst, Limit: q.Limit, Offset: q.Offset,
	}, nil
}
