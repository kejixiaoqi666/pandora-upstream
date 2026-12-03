package service

// 账号的分流规则审计命中（后台用户详情「节点访问」页签）：节点按（订阅, 审计编号）计的次数，access 模块入账。
// 只有审计名与次数，没有访问目标与来源，所以不打码、不另写查看审计。

import (
	"context"
	"time"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// OpsAuditHits 由 access 模块实现（access/service/audit.go），启动装配时经 UseOpsAuditHits 注入。
type OpsAuditHits interface {
	AuditDaysForUIDs(ctx context.Context, uids []int64, days int) ([]accesssvc.AuditDay, error)
}

// UseOpsAuditHits 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsAuditHits(a OpsAuditHits) { s.auditHits = a }

// AuditHitDay 是某天某审计名的命中次数（账号全部订阅相加）。
type AuditHitDay struct {
	Day  time.Time
	Name string
	Hits int64
}

// UserAuditHits 读一个账号最近 days 天（含今天，UTC）每天每个审计名的命中，日期新到旧。账号没有订阅时返回空。
func (s *Service) UserAuditHits(ctx context.Context, userID uuid.UUID, days int) ([]AuditHitDay, error) {
	if _, err := principal(ctx); err != nil {
		return nil, err
	}
	if s.auditHits == nil {
		return nil, errs.Wrap(errs.Unavailable, errNotWired)
	}
	subs, err := s.needSubs()
	if err != nil {
		return nil, err
	}
	if _, ok, err := s.repo.UserByID(ctx, userID); err != nil {
		return nil, err
	} else if !ok {
		return nil, errs.New(errs.NotFound)
	}
	uids, err := subs.NodeUIDsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.auditHits.AuditDaysForUIDs(ctx, uids, days)
	if err != nil {
		return nil, err
	}
	out := make([]AuditHitDay, 0, len(rows))
	for _, r := range rows {
		out = append(out, AuditHitDay(r))
	}
	return out, nil
}
