package service

import (
	"context"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
)

// TraceActionIPRow 是「操作」排行的一行；IP 只给打码后的形式，明文经 Token 调 TraceReveal 取。
type TraceActionIPRow struct {
	Token       string
	IPMasked    string
	Geo         string
	NetworkKind string
	// Counts 是各操作类型的次数（键同 audit 的 TraceAct*），没做过的类型不在里面
	Counts   map[string]int
	Total    int
	Accounts int
	Last     time.Time
}

// TraceActionReport 是溯源总览的「操作」排行：用户关键操作按类型合计，以及操作最多的来源 IP。
// 支付按订单号回挂下单时的真实 IP；UnmatchedPayments 是挂不上的成功支付（后台、分销代开的订单）。
type TraceActionReport struct {
	Window            string
	Since             time.Time
	Groups            []auditsvc.TraceActionGroup
	IPs               []TraceActionIPRow
	UnmatchedPayments int
}

// TraceActions 返回时间窗内的操作类型合计与操作最多的来源 IP。列表只给打码 IP 与「显示」令牌，不写审计。
func (s *Service) TraceActions(ctx context.Context, window string) (TraceActionReport, error) {
	p, err := principal(ctx)
	if err != nil {
		return TraceActionReport{}, err
	}
	win, since, err := s.traceWindow(window)
	if err != nil {
		return TraceActionReport{}, err
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return TraceActionReport{}, err
	}
	set, err := s.ops.TraceActions(ctx, auditsvc.TraceActionQuery{Since: since})
	if err != nil {
		return TraceActionReport{}, err
	}
	now := s.now()
	rows := make([]TraceActionIPRow, 0, len(set.IPs))
	for _, r := range set.IPs {
		loc := s.geo.Lookup(r.IP)
		rows = append(rows, TraceActionIPRow{
			Token:       traceToken(sealer, p.UserID, r.IP, now),
			IPMasked:    maskIP(r.IP),
			Geo:         loc.Display,
			NetworkKind: string(loc.Kind),
			Counts:      r.Counts,
			Total:       r.Total,
			Accounts:    r.Accounts,
			Last:        r.Last,
		})
	}
	return TraceActionReport{Window: win, Since: since, Groups: set.Groups, IPs: rows, UnmatchedPayments: set.UnmatchedPayments}, nil
}
