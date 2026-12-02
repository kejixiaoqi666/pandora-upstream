package service

// 账号的节点访问留证（后台「节点访问」）：节点上报、access 模块入库的事实，按账号读。
// 只给管理员；来源 IP 默认打码，明文走溯源总览同一套「显示」令牌（TraceReveal，那里写查看明文的审计）；
// 每次查询本身也写一条审计（security.node_access_viewed，只记账号、日期范围、筛选条件和返回条数，不记 IP 与目标明文）。

import (
	"context"
	"time"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// OpsNodeAccess 由 access 模块实现（access/service/read.go），启动装配时经 UseOpsNodeAccess 注入。
type OpsNodeAccess interface {
	ListDaily(ctx context.Context, q accesssvc.DailyQuery) (accesssvc.DailyPage, error)
}

// UseOpsNodeAccess 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsNodeAccess(a OpsNodeAccess) { s.nodeAccess = a }

// NodeAccessQuery 是「节点访问」的查询；From、To 是 UTC 日期（含两端），空的按最近 7 天。
type NodeAccessQuery struct {
	From, To      time.Time
	Src, Dst      string
	Limit, Offset int
}

// NodeAccessItem 是一行：某天、某来源、某入站到某目标的连接数。
type NodeAccessItem struct {
	ServerID    uuid.UUID
	Day         time.Time
	SrcMasked   string
	Token       string // 解开明文来源 IP 的「显示」令牌（走溯源总览的 reveal 接口）
	Geo         string
	NetworkKind string
	Inbound     string
	Dst         string
	Port        int
	Network     string
	Conns, Fail int64
	FirstAt     time.Time
	LastAt      time.Time
	// Spans 是当天（UTC）有过这条连接的分钟区间，分钟是 UTC 0 点起算的序号
	Spans []AccessSpan
}

// AccessSpan 是活跃分钟的一段（含两端）。
type AccessSpan struct{ From, To int }

// NodeAccessGap 说明某台服务器某天记录不完整。
type NodeAccessGap struct {
	ServerID uuid.UUID
	Day      time.Time
	Reason   string
	Windows  int64
	Lost     int64
}

// NodeAccessPage 是一页结果。
type NodeAccessPage struct {
	Items    []NodeAccessItem
	Total    int64
	Gaps     []NodeAccessGap
	From, To time.Time
}

// UserNodeAccess 读一个账号的节点访问日汇总（按日期倒序）与同范围的缺口。账号没有订阅时返回空页。
func (s *Service) UserNodeAccess(ctx context.Context, userID uuid.UUID, q NodeAccessQuery) (NodeAccessPage, error) {
	p, err := principal(ctx)
	if err != nil {
		return NodeAccessPage{}, err
	}
	if s.nodeAccess == nil {
		return NodeAccessPage{}, errs.Wrap(errs.Unavailable, errNotWired)
	}
	subs, err := s.needSubs()
	if err != nil {
		return NodeAccessPage{}, err
	}
	if _, ok, err := s.repo.UserByID(ctx, userID); err != nil {
		return NodeAccessPage{}, err
	} else if !ok {
		return NodeAccessPage{}, errs.New(errs.NotFound)
	}
	now := s.now().UTC()
	from, to := q.From, q.To
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -6)
	}
	uids, err := subs.NodeUIDsByUser(ctx, userID)
	if err != nil {
		return NodeAccessPage{}, err
	}
	page, err := s.nodeAccess.ListDaily(ctx, accesssvc.DailyQuery{
		NodeUIDs: uids, From: from, To: to, Src: q.Src, Dst: q.Dst, Limit: q.Limit, Offset: q.Offset,
	})
	if err != nil {
		return NodeAccessPage{}, err
	}
	// 先写审计再返回数据：审计写不进去就不给看。
	filter := map[string]any{
		"from": from.UTC().Format(time.DateOnly), "to": to.UTC().Format(time.DateOnly),
		"limit": q.Limit, "offset": q.Offset, "returned": len(page.Items), "total": page.Total,
		"has_src_filter": q.Src != "", "has_dst_filter": q.Dst != "",
	}
	if err := s.ops.RecordNodeAccessView(ctx, userID, filter); err != nil {
		return NodeAccessPage{}, err
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return NodeAccessPage{}, err
	}
	out := NodeAccessPage{
		Items: make([]NodeAccessItem, 0, len(page.Items)), Total: page.Total, Gaps: make([]NodeAccessGap, 0, len(page.Gaps)),
		From: from.UTC().Truncate(24 * time.Hour), To: to.UTC().Truncate(24 * time.Hour),
	}
	for _, it := range page.Items {
		src := ""
		if it.Src.IsValid() {
			src = it.Src.String()
		}
		if it.Src.IsValid() && it.Src.IsUnspecified() {
			// 自家中转的占位来源（access 入账时并成 0.0.0.0）：不是真地址，不给归属与「显示」令牌
			out.Items = append(out.Items, NodeAccessItem{
				ServerID: it.ServerID, Day: it.Day, SrcMasked: "自家中转", Inbound: it.Inbound, Dst: it.Dst, Port: it.Port, Network: it.Network,
				Conns: it.Conns, Fail: it.Fail, FirstAt: it.FirstAt, LastAt: it.LastAt, Spans: spansOf(it.Spans),
			})
			continue
		}
		loc := s.geo.Lookup(src)
		out.Items = append(out.Items, NodeAccessItem{
			ServerID: it.ServerID, Day: it.Day, SrcMasked: maskIP(src), Token: traceToken(sealer, p.UserID, src, now),
			Geo: loc.Display, NetworkKind: string(loc.Kind), Inbound: it.Inbound, Dst: it.Dst, Port: it.Port, Network: it.Network,
			Conns: it.Conns, Fail: it.Fail, FirstAt: it.FirstAt, LastAt: it.LastAt, Spans: spansOf(it.Spans),
		})
	}
	for _, g := range page.Gaps {
		out.Gaps = append(out.Gaps, NodeAccessGap{ServerID: g.ServerID, Day: g.Day, Reason: g.Reason, Windows: g.Windows, Lost: g.Lost})
	}
	return out, nil
}

func spansOf(in []accesssvc.Span) []AccessSpan {
	out := make([]AccessSpan, len(in))
	for i, s := range in {
		out[i] = AccessSpan{From: s.From, To: s.To}
	}
	return out
}
