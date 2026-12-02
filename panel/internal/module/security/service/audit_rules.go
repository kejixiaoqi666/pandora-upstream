package service

// 防御中心「规则审计」：分流规则带审计名的命中汇总（节点只报审计编号与次数，access 入库）。
// 订阅换成账号在 app 的适配器里做（subscription），邮箱由这里经 UserDirectory 补。

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// AuditAccountHits 是一个账号在某审计名下的命中次数。
type AuditAccountHits struct {
	UserID uuid.UUID
	Email  string
	Hits   int64
}

// AuditRuleFacts 是一个审计名在一段日子里的汇总：总命中、涉及订阅数与命中最多的账号。
type AuditRuleFacts struct {
	Name string
	Hits int64
	Subs int64
	Top  []AuditAccountHits
}

// AuditRuleSource 读审计汇总；app 的适配器组合 access 与 subscription 满足。
type AuditRuleSource interface {
	AuditRules(ctx context.Context, days int) ([]AuditRuleFacts, error)
}

// UseAuditRules 接上审计汇总端口（可选；没装配时接口回 503）。
func (s *Service) UseAuditRules(a AuditRuleSource) { s.auditRules = a }

// AuditRules 读最近 days 天（含今天，UTC）每个审计名的命中汇总，命中多的在前；邮箱查不到的留空。
func (s *Service) AuditRules(ctx context.Context, days int) ([]AuditRuleFacts, error) {
	if s.auditRules == nil {
		return nil, errs.Newf(errs.Unavailable, "规则审计未装配")
	}
	rules, err := s.auditRules.AuditRules(ctx, days)
	if err != nil {
		return nil, err
	}
	if s.dir == nil {
		return rules, nil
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
