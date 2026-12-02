package service

// 分流规则的审计名（pdnd 批 1e）：保存时把名字换成 access 登记的稳定编号写进 node_routes.audit_id，
// 读出时把编号换回名字；节点配置里只带编号（routes[].audit）。

import (
	"context"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// resolveAudit 给带审计名的规则填登记编号（新名字当场登记）。没装配审计端口时不接受审计名。
func (s *Service) resolveAudit(ctx context.Context, routes []RoutingRule) error {
	var names []string
	for _, r := range routes {
		if r.Audit != "" {
			names = append(names, r.Audit)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if s.ruleAudit == nil {
		return errs.Invalid(map[string]string{"routes": "面板没有启用规则审计，不能填审计名"})
	}
	ids, err := s.ruleAudit.EnsureAuditNames(ctx, names)
	if err != nil {
		return err
	}
	for i := range routes {
		if routes[i].Audit == "" {
			continue
		}
		id, ok := ids[strings.ToLower(routes[i].Audit)]
		if !ok {
			return errs.Newf(errs.Internal, "审计名登记后查不到："+routes[i].Audit)
		}
		routes[i].AuditID = id
	}
	return nil
}

// fillAuditNames 给带审计编号的规则补上名字（后台回显与修订号都用名字）。
func (s *Service) fillAuditNames(ctx context.Context, routes []RoutingRule) error {
	var ids []int64
	for _, r := range routes {
		if r.AuditID > 0 {
			ids = append(ids, r.AuditID)
		}
	}
	if len(ids) == 0 || s.ruleAudit == nil {
		return nil
	}
	names, err := s.ruleAudit.AuditNamesByID(ctx, ids)
	if err != nil {
		return err
	}
	for i := range routes {
		if routes[i].AuditID > 0 {
			routes[i].Audit = names[routes[i].AuditID]
		}
	}
	return nil
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
