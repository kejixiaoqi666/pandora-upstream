package service

// 后台「安全 › 日志 › 高级 › 规则审计」：分流规则带审计名的命中汇总（节点只报审计编号与次数，access 入账）。
// 订阅号换成订阅与它的主人在 app 的适配器里做（access + subscription），邮箱在这里经 UserDirectory 补。
// 只有审计名与次数，没有访问目标与来源，所以不另写查看审计。

import (
	"context"

	"github.com/google/uuid"
)

// AuditSubHits 是一份订阅在某审计名下的命中次数，带订阅的称呼（没起就空）与主人。
type AuditSubHits struct {
	SubscriptionID uuid.UUID
	Label          string
	UserID         uuid.UUID
	Email          string
	Hits           int64
}

// AuditRuleFacts 是一个审计名在一段日子里的汇总：总命中、涉及订阅数与命中最多的几份订阅（按订阅列，不按账号合并）。
type AuditRuleFacts struct {
	Name string
	Hits int64
	Subs int64
	Top  []AuditSubHits
}

// AuditRuleSource 读审计汇总；app 的适配器组合 access 与 subscription 满足。
type AuditRuleSource interface {
	AuditRules(ctx context.Context, days int) ([]AuditRuleFacts, error)
}

// UseAuditRules 接上审计汇总端口（必需，进 MissingPorts）。
func (s *Service) UseAuditRules(a AuditRuleSource) { s.auditRules = a }

// AuditRules 读最近 days 天（含今天，UTC）每个审计名的命中汇总，命中多的在前；邮箱查不到（账号已删）的留空。
func (s *Service) AuditRules(ctx context.Context, days int) ([]AuditRuleFacts, error) {
	rules, err := s.auditRules.AuditRules(ctx, days)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, r := range rules {
		for _, t := range r.Top {
			ids = append(ids, t.UserID)
		}
	}
	if len(ids) == 0 {
		return rules, nil
	}
	emails, err := s.dir.Emails(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range rules {
		for j := range rules[i].Top {
			rules[i].Top[j].Email = emails[rules[i].Top[j].UserID]
		}
	}
	return rules, nil
}
