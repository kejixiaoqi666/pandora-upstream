package service

// 分流规则审计（特性 audit_v1）：规则可带审计名，保存时经 access 登记成稳定编号（node_routes.audit_id），
// 配置文档 routes[].audit 带编号下发；节点按（订阅, 编号）计命中次数上报，这里收下转给 access 入账、回 AuditAck。
// 审计名与命中汇总的表归 access，这里只经 AuditSink 端口用它的服务。

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// FeatureAudit 是「能上报分流规则审计命中」的能力名（Hello.features / Welcome.features），与 pdnd `panel/types.go` 同值。
const FeatureAudit = "audit_v1"

// AuditSink 是 access 模块的审计面；*accesssvc.Service 满足。
type AuditSink interface {
	IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) (skipped int, err error)
	EnsureAuditNames(ctx context.Context, names []string) (map[string]int64, error)
	AuditNamesByID(ctx context.Context, ids []int64) (map[int64]string, error)
}

// UseAudit 装配审计端口。可选：没装配（如旧测试装配）就不声明 audit_v1、规则不能带审计名，MissingPorts 不算它。
func (s *Service) UseAudit(a AuditSink) { s.audits = a }

// AuditBackend 是 SessionBackend 的可选扩展：实现了且装配了审计端口才收审计上报。
type AuditBackend interface {
	AuditEnabled() bool
	IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) (skipped int, err error)
}

var _ AuditBackend = (*Service)(nil)

// AuditEnabled 实现 AuditBackend：装配了审计端口就声明。审计没有单独开关：只有规则带了审计名才计数，不带就什么也不报。
func (s *Service) AuditEnabled() bool { return s.audits != nil }

// IngestAudit 实现 AuditBackend：转给 access 模块。
func (s *Service) IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) (int, error) {
	if s.audits == nil {
		return 0, errors.New("node: 审计端口未装配")
	}
	return s.audits.IngestAudit(ctx, serverID, reportID, hits)
}

// HandleAudit 入账一份审计上报并回 ack。没协商 audit_v1 的流发来的忽略（不该发）。
// 入账成功或上报本身不合规才回 ack；临时失败不回，节点过 2 分钟按同一 report_id 重发，面板按（服务器, report_id）去重。
func (s *Session) HandleAudit(ctx context.Context, reportID string, hits []accesssvc.AuditHit) {
	be, ok := s.m.b.(AuditBackend)
	if !ok || !s.auditV1 {
		return
	}
	skipped, err := be.IngestAudit(ctx, s.serverID, reportID, hits)
	switch {
	case err == nil:
		if skipped > 0 {
			s.log(ctx).Warn("审计上报里有不合规的条目，已跳过", zap.Int("skipped", skipped), zap.String("report_id", reportID))
		}
	case errors.Is(err, accesssvc.ErrAuditInvalid):
		s.log(ctx).Warn("审计上报不合规，丢弃并回 ack", zap.String("report_id", reportID), zap.Int("hits", len(hits)))
	default:
		s.log(ctx).Error("记录审计命中失败，不回 ack，节点会重发", zap.Error(err), zap.String("report_id", reportID))
		return
	}
	s.enqueue(Outbound{Kind: OutAuditAck, ReportID: reportID})
}

// resolveAudit 把规则上的审计名登记成编号写进 AuditID（validateRouting 已清掉调用方带来的编号）。
// 在写路由的事务里调：登记与规则替换一起提交或一起回滚。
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
	if s.audits == nil {
		return errs.Invalid(map[string]string{"routes": "面板没有启用分流规则审计，规则不能带审计名"})
	}
	ids, err := s.audits.EnsureAuditNames(ctx, names)
	if err != nil {
		return err
	}
	for i := range routes {
		if routes[i].Audit != "" {
			routes[i].AuditID = ids[strings.ToLower(routes[i].Audit)]
		}
	}
	return nil
}

// fillAuditNames 按编号补规则上的审计名（读出给后台回显）。登记表里查不到的编号（不该有，外键 RESTRICT）留空名。
func (s *Service) fillAuditNames(ctx context.Context, routes []RoutingRule) error {
	ids := make([]int64, 0)
	for _, r := range routes {
		if r.AuditID > 0 && !slices.Contains(ids, r.AuditID) {
			ids = append(ids, r.AuditID)
		}
	}
	if len(ids) == 0 || s.audits == nil {
		return nil
	}
	names, err := s.audits.AuditNamesByID(ctx, ids)
	if err != nil {
		return err
	}
	for i := range routes {
		routes[i].Audit = names[routes[i].AuditID]
	}
	return nil
}

// fillEffectiveAuditNames 给生效路由预览补审计名，口径同 fillAuditNames。
func (s *Service) fillEffectiveAuditNames(ctx context.Context, routes []EffectiveRoute) error {
	rules := make([]RoutingRule, len(routes))
	for i, r := range routes {
		rules[i].AuditID = r.AuditID
	}
	if err := s.fillAuditNames(ctx, rules); err != nil {
		return err
	}
	for i := range routes {
		routes[i].Audit = rules[i].Audit
	}
	return nil
}
