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

// guardAudit 把 access 的审计汇总（按订阅号）换成安全中心「规则审计」要的样子：每个审计名命中最多的 AuditTopN 份订阅，
// 逐份带上订阅的称呼与主人（订阅号 → 订阅 → 账号经 subscription）。不按账号合并：只拿到前 N 份订阅，按账号合并出来的
// 不是账号的全量排行（订阅多、每份都没进前 N 的账号会整个漏掉），所以页面按订阅列。找不到的订阅（已删）不列。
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
	ids, subs := map[int64]uuid.UUID{}, map[uuid.UUID]subsvc.Subscription{}
	if len(uids) > 0 {
		if ids, err = g.s.SubscriptionIDsByNodeUIDs(ctx, uids); err != nil {
			return nil, err
		}
		list := make([]uuid.UUID, 0, len(ids))
		for _, id := range ids {
			list = append(list, id)
		}
		if subs, err = g.s.SubscriptionsByIDs(ctx, list); err != nil {
			return nil, err
		}
	}
	out := make([]securitysvc.AuditRuleFacts, 0, len(rules))
	for _, r := range rules {
		top := make([]securitysvc.AuditSubHits, 0, len(r.Top))
		// 宽限期里一份订阅有两个用户号，排行里并成一行再按命中数重排
		at := make(map[uuid.UUID]int, len(r.Top))
		for _, t := range r.Top {
			sub, ok := subs[ids[t.NodeUID]]
			if !ok {
				continue
			}
			if i, dup := at[sub.ID]; dup {
				top[i].Hits += t.Hits
				continue
			}
			at[sub.ID] = len(top)
			label := ""
			if sub.Label != nil {
				label = *sub.Label
			}
			top = append(top, securitysvc.AuditSubHits{SubscriptionID: sub.ID, Label: label, UserID: sub.UserID, Hits: t.Hits})
		}
		slices.SortStableFunc(top, func(a, b securitysvc.AuditSubHits) int { return cmp.Compare(b.Hits, a.Hits) })
		out = append(out, securitysvc.AuditRuleFacts{Name: r.Name, Hits: r.Hits, Subs: r.UIDs, Top: top})
	}
	return out, nil
}
