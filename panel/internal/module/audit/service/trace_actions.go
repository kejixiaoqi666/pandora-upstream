package service

import (
	"context"
	"time"
)

// 溯源「操作」排行的审计读（identity 的 trace_actions.go 调用）：用户关键操作按类型分组、按来源 IP 数。
// 只算 actor_kind 为 user / anonymous 的事件；支付按订单号回挂下单时的真实 IP（见 repo/trace_actions.go）。

// 操作类型（与前端 trace.ts 的 ACTION_GROUPS 同值）。
const (
	TraceActLogin       = "login"
	TraceActLoginFailed = "login_failed"
	TraceActRegistered  = "registered"
	TraceActLink        = "link"
	TraceActPassword    = "password"
	TraceActOrder       = "order"
	TraceActPayment     = "payment"
)

// traceActionIPMax 是「操作」排行最多给几个 IP。
const traceActionIPMax = 200

// TraceActionQuery 是「操作」排行的条件。
type TraceActionQuery struct {
	Since time.Time
	// Limit 是按操作总数取的头部 IP 数；0 或超限取 traceActionIPMax
	Limit int
}

// TraceActionGroup 是一个操作类型在窗内的合计。
type TraceActionGroup struct {
	Group    string
	Events   int
	IPs      int
	Accounts int
}

// TraceActionIP 是一个来源 IP 上各操作类型的次数。
type TraceActionIP struct {
	// IP 是解封后的明文（解不开为空串）
	IP     string
	Counts map[string]int
	Total  int
	// Accounts 是各类型账号数里最大的一个（同一账号做多种操作不重复相加；至少这么多不同账号）
	Accounts int
	Last     time.Time
}

// TraceActionSet 是「操作」排行：各类型合计、头部 IP、挂不上下单 IP 的成功支付数。
type TraceActionSet struct {
	Groups            []TraceActionGroup
	IPs               []TraceActionIP
	UnmatchedPayments int
}

// TraceActions 按操作类型汇总 since 之后用户的关键操作，并给出操作最多的来源 IP。
func (s *Service) TraceActions(ctx context.Context, q TraceActionQuery) (TraceActionSet, error) {
	since := q.Since
	if since.IsZero() {
		since = time.Now().Add(-24 * time.Hour)
	}
	limit := q.Limit
	if limit <= 0 || limit > traceActionIPMax {
		limit = traceActionIPMax
	}
	groups, err := s.repo.TraceActionGroups(ctx, since)
	if err != nil {
		return TraceActionSet{}, err
	}
	ipRows, err := s.repo.TraceActionIPs(ctx, since, limit)
	if err != nil {
		return TraceActionSet{}, err
	}
	unmatched, err := s.repo.TraceUnmatchedPayments(ctx, since)
	if err != nil {
		return TraceActionSet{}, err
	}
	out := TraceActionSet{Groups: make([]TraceActionGroup, 0, len(groups)), IPs: []TraceActionIP{}, UnmatchedPayments: unmatched}
	for _, g := range groups {
		out.Groups = append(out.Groups, TraceActionGroup{Group: g.Grp, Events: g.Events, IPs: g.IPs, Accounts: g.Accounts})
	}
	// SQL 已按总数、IP 排好，同一 IP 的各类型行连在一起
	idx := map[string]int{}
	for _, r := range ipRows {
		i, ok := idx[r.IPKey]
		if !ok {
			i = len(out.IPs)
			idx[r.IPKey] = i
			out.IPs = append(out.IPs, TraceActionIP{IP: s.openIP(r.IPEnc), Counts: map[string]int{}})
		}
		row := &out.IPs[i]
		row.Counts[r.Grp] = r.N
		row.Total += r.N
		if r.Accounts > row.Accounts {
			row.Accounts = r.Accounts
		}
		if r.LastAt.After(row.Last) {
			row.Last = r.LastAt
		}
	}
	return out, nil
}
