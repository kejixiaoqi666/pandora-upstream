package app

import (
	"context"
	"sort"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// guardAudit 把 access 的审计汇总（按订阅号）换成防御中心要的按账号汇总：订阅号 → 订阅 → 账号走 subscription，
// 同一账号多份订阅的次数相加；找不到主人的订阅（已删）不列。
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
	subs, err := g.s.SubscriptionIDsByNodeUIDs(ctx, uids)
	if err != nil {
		return nil, err
	}
	subIDs := make([]uuid.UUID, 0, len(subs))
	for _, id := range subs {
		subIDs = append(subIDs, id)
	}
	owners, err := g.s.OwnersBySubscription(ctx, subIDs)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.AuditRuleFacts, 0, len(rules))
	for _, r := range rules {
		byUser := map[uuid.UUID]int64{}
		for _, t := range r.Top {
			if owner, ok := owners[subs[t.NodeUID]]; ok {
				byUser[owner] += t.Hits
			}
		}
		top := make([]securitysvc.AuditAccountHits, 0, len(byUser))
		for id, n := range byUser {
			top = append(top, securitysvc.AuditAccountHits{UserID: id, Hits: n})
		}
		sort.Slice(top, func(i, j int) bool {
			if top[i].Hits != top[j].Hits {
				return top[i].Hits > top[j].Hits
			}
			return top[i].UserID.String() < top[j].UserID.String()
		})
		out = append(out, securitysvc.AuditRuleFacts{Name: r.Name, Hits: r.Hits, Subs: r.UIDs, Top: top})
	}
	return out, nil
}
