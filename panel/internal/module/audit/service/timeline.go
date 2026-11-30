package service

import (
	"context"
	"strings"

	"github.com/aegispanel/aegis/internal/module/audit/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// 用户时间线的类别。后台页签的筛选项与这里一一对应；前端的中文名在 audit-detail 里。
const (
	TimelineSecurity     = "security"     // 登录与安全
	TimelineOrders       = "orders"       // 订单与付款
	TimelineSubscription = "subscription" // 订阅
	TimelineTickets      = "tickets"      // 工单
	TimelineMoney        = "money"        // 佣金、提现、礼品卡
	TimelineAdmin        = "admin"        // 管理员对该账号的操作
)

// TimelineCategories 是时间线可选的类别，空串表示全部。
var TimelineCategories = []string{TimelineSecurity, TimelineOrders, TimelineSubscription, TimelineTickets, TimelineMoney, TimelineAdmin}

// timelinePrefixes 是各类别的 action 前缀（admin 类按操作者身份筛，不在这里）。
var timelinePrefixes = map[string][]string{
	TimelineSecurity:     {"user.login", "user.logout", "user.registered", "user.reauthenticated", "user.password", "user.email", "session.", "auth.", "telegram.", "login", "password"},
	TimelineOrders:       {"order.", "payment.", "late_payment.", "balance."},
	TimelineSubscription: {"subscription.", "traffic."},
	TimelineTickets:      {"ticket."},
	TimelineMoney:        {"withdrawal.", "commission.", "gift_card."},
}

// timelineExcluded 不进时间线：订阅拉取量大，另有「订阅拉取」「节点访问」页签。
var timelineExcluded = []string{"subscription.fetch"}

// Timeline 取某个用户的操作时间线：他本人做的，加上管理员等对这个账号做的。
// category 为空取全部；不认识的类别回 422。按时间倒序分页，行与审计列表同形（含来源 IP，口径同审计列表）。
func (s *Service) Timeline(ctx context.Context, userID uuid.UUID, category string, p Page) ([]Row, int64, error) {
	category = strings.TrimSpace(category)
	q := repo.Query{SubjectID: &userID, ExcludeActions: timelineExcluded}
	switch category {
	case "":
	case TimelineAdmin:
		q.ActorKind = "admin"
	default:
		prefixes, ok := timelinePrefixes[category]
		if !ok {
			return nil, 0, errs.Invalid(map[string]string{"category": "类别不认识"})
		}
		q.ActionPrefixes = prefixes
	}

	limit := p.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	offset := max(p.Offset, 0)

	total, _, err := s.repo.Count(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	recs, err := s.repo.List(ctx, q, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.enrich(ctx, recs)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}
