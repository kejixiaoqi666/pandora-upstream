package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// 两条「入口」家族规则（V-76）：用登录与注册来源（login_source.go）和订阅拉取、订单对照。都不是强证据。
// 规则编号。
const (
	RuleForeignPaidIdle = "foreign_paid_no_activity_48h"
	RuleEntryMismatch   = "entry_ip_change_subscription_correlation"
)

const (
	foreignPaidIdleAfter = 48 * time.Hour
	entryMinPulls        = 3
)

// evalForeignPaidIdle：境外注册、已付款、开通满 48 小时，近一个窗口内没有一次成功拉取，流量也是 0。
func evalForeignPaidIdle(srcs []repo.LoginSource, paid bool, f AccountFact, hasFt bool, okPulls int, now time.Time) (Hit, bool) {
	if !paid || !hasFt || okPulls > 0 || f.UsedBytes > 0 || now.Sub(f.Created) < foreignPaidIdleAfter {
		return Hit{}, false
	}
	for _, x := range srcs {
		if x.Registered && !x.Domestic && x.Country != "" {
			return Hit{Code: RuleForeignPaidIdle, Score: weightOf(RuleForeignPaidIdle), Evidence: map[string]any{
				"country": x.Country, "age_hours": int(now.Sub(f.Created) / time.Hour),
			}}, true
		}
	}
	return Hit{}, false
}

// evalEntryMismatch：近一个窗口内的登录来源国家，和订阅拉取来源国家没有交集（只算认得出国家的；拉取至少 entryMinPulls 次）。
func evalEntryMismatch(srcs []repo.LoginSource, pulls []obs, since time.Time) (Hit, bool) {
	login := map[string]struct{}{}
	for _, x := range srcs {
		if x.Country != "" && !x.LastAt.Before(since) {
			login[x.Country] = struct{}{}
		}
	}
	fetch := map[string]struct{}{}
	n := 0
	for _, o := range pulls {
		if !o.ok {
			continue
		}
		if c := countryOf(o.class); c != "" {
			fetch[c] = struct{}{}
			n++
		}
	}
	if len(login) == 0 || n < entryMinPulls {
		return Hit{}, false
	}
	for c := range login {
		if _, ok := fetch[c]; ok {
			return Hit{}, false
		}
	}
	return Hit{Code: RuleEntryMismatch, Score: weightOf(RuleEntryMismatch), Evidence: map[string]any{
		"login_countries": sortedKeys(login), "fetch_countries": sortedKeys(fetch), "pulls": n,
	}}, true
}

// entryHits 给有登录来源的账号算两条入口规则。读不到登录来源或付费状态返回错误（整轮放弃重试，理由同节点侧事实）。
func (s *Service) entryHits(ctx context.Context, now time.Time, factOf map[uuid.UUID]AccountFact, byUser map[uuid.UUID]*acctInput) (map[uuid.UUID][]Hit, error) {
	rows, err := s.repo.LoginSourcesSince(ctx, now.Add(-loginRetention))
	if err != nil {
		return nil, err
	}
	bySrc := map[uuid.UUID][]repo.LoginSource{}
	var foreign []uuid.UUID
	for _, r := range rows {
		if _, ok := bySrc[r.UserID]; !ok {
			bySrc[r.UserID] = nil
		}
		bySrc[r.UserID] = append(bySrc[r.UserID], r)
		if r.Registered && !r.Domestic && r.Country != "" {
			foreign = append(foreign, r.UserID)
		}
	}
	var paid map[uuid.UUID]bool
	if s.paid != nil && len(foreign) > 0 {
		if paid, err = s.paid.PaidUsers(ctx, foreign); err != nil {
			return nil, err
		}
	}
	out := map[uuid.UUID][]Hit{}
	since := now.Add(-behaviorWindow)
	for id, srcs := range bySrc {
		var pulls []obs
		if a := byUser[id]; a != nil {
			pulls = a.obs
		}
		okPulls := 0
		for _, o := range pulls {
			if o.ok {
				okPulls++
			}
		}
		f, hasFt := factOf[id]
		if h, ok := evalForeignPaidIdle(srcs, paid[id], f, hasFt, okPulls, now); ok {
			out[id] = append(out[id], h)
		}
		if h, ok := evalEntryMismatch(srcs, pulls, since); ok {
			out[id] = append(out[id], h)
		}
	}
	return out, nil
}
