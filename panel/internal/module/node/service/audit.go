package service

// 分流规则审计（特性 audit_v1）的会话端：协商、入账、回 ack。入账在 access 模块（accesssvc.IngestAudit），
// 这里只做会话相关的事——没装配入账端口就不声明 audit_v1，节点不发；已声明的流收到上报，入账成功（或上报本身不合规）
// 才回 AuditAck，临时失败不回，节点 2 分钟后原样重发，面板按（服务器, report_id）去重。

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.uber.org/zap"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
)

// FeatureAuditV1 是「能收分流规则审计上报」的能力名（Hello.features / Welcome.features）。
const FeatureAuditV1 = "audit_v1"

// AuditSink 是 access 模块的审计面：入账，以及分流规则保存与回显时审计名与编号的互换；*accesssvc.Service 满足。
type AuditSink interface {
	IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) error
	EnsureAuditNames(ctx context.Context, names []string) (map[string]int64, error)
	AuditNamesByID(ctx context.Context, ids []int64) (map[int64]string, error)
}

// UseAudit 装配审计端口。可选：没装配就不声明 audit_v1，分流规则也不接受审计名。
func (s *Service) UseAudit(a AuditSink) { s.ruleAudit = a }

// AuditBackend 是 SessionBackend 的可选扩展：实现了且装配了入账端口才收审计上报。
type AuditBackend interface {
	AuditEnabled() bool
	IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) error
}

var _ AuditBackend = (*Service)(nil)

// AuditEnabled 实现 AuditBackend。
func (s *Service) AuditEnabled() bool { return s.ruleAudit != nil }

// IngestAudit 实现 AuditBackend：转给 access 模块。
func (s *Service) IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []accesssvc.AuditHit) error {
	if s.ruleAudit == nil {
		return errors.New("node: 审计入账端口未装配")
	}
	return s.ruleAudit.IngestAudit(ctx, serverID, reportID, hits)
}

// HandleAudit 入账一份审计上报并回 ack。没协商 audit_v1 的流发来的忽略（不该发）。
func (s *Session) HandleAudit(ctx context.Context, reportID string, hits []accesssvc.AuditHit) {
	be, ok := s.m.b.(AuditBackend)
	if !ok || !s.auditV1 {
		return
	}
	err := be.IngestAudit(ctx, s.serverID, reportID, hits)
	switch {
	case err == nil:
	case errors.Is(err, accesssvc.ErrAuditInvalid):
		s.log(ctx).Warn("审计上报不合规，丢弃并回 ack", zap.String("report_id", reportID))
	default:
		s.log(ctx).Error("记录审计命中失败，不回 ack，节点会重发", zap.Error(err), zap.String("report_id", reportID))
		return
	}
	s.enqueue(Outbound{Kind: OutAuditAck, ReportID: reportID})
}
