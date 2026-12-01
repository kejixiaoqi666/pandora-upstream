package app

import (
	"cmp"
	"context"
	"slices"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// guardAudit 把 access 的审计汇总（按订阅号）换成安全中心「规则审计」要的按账号汇总：订阅号 → 订阅 → 账号经 subscription，
// 同一账号的几份订阅次数相加；找不到主人的订阅（已删）不列。Top 只来自每个审计名命中最多的 AuditTopN 个订阅。
type guardAudit struct {
	a *accesssvc.Service
	s *subsvc.Service
}

func (g guardAudit) AuditRules(ctx context.Context, days int) ([]securitysvc.AuditRuleFacts, error) {
	rules, err := g.a.AuditRules(ctx, days)
	if err != nil {
		return nil, err
	}
	var uids []int64
	for _, r := range rules {
		for _, t := range r.Top {
			uids = append(uids, t.NodeUID)
		}
	}
	subs, owners := map[int64]uuid.UUID{}, map[uuid.UUID]uuid.UUID{}
	if len(uids) > 0 {
		if subs, err = g.s.SubscriptionIDsByNodeUIDs(ctx, uids); err != nil {
			return nil, err
		}
		ids := make([]uuid.UUID, 0, len(subs))
		for _, id := range subs {
			ids = append(ids, id)
		}
		if owners, err = g.s.OwnersBySubscription(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make([]securitysvc.AuditRuleFacts, 0, len(rules))
	for _, r := range rules {
		byUser := map[uuid.UUID]int64{}
		for _, t := range r.Top {
			if sub, ok := subs[t.NodeUID]; ok {
				if owner, ok := owners[sub]; ok {
					byUser[owner] += t.Hits
				}
			}
		}
		top := make([]securitysvc.AuditAccountHits, 0, len(byUser))
		for id, n := range byUser {
			top = append(top, securitysvc.AuditAccountHits{UserID: id, Hits: n})
		}
		slices.SortFunc(top, func(a, b securitysvc.AuditAccountHits) int {
			return cmp.Or(cmp.Compare(b.Hits, a.Hits), cmp.Compare(a.UserID.String(), b.UserID.String()))
		})
		out = append(out, securitysvc.AuditRuleFacts{Name: r.Name, Hits: r.Hits, Subs: r.UIDs, Top: top})
	}
	return out, nil
}
