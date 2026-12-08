package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// PausedItem 是后台「已暂停」列表的一份。
type PausedItem struct {
	ID, UserID, PlanID uuid.UUID
	Email, PlanName    string
	Label              *string
	Reseller           bool
	PausedAt           time.Time
	PausedBy           string
	PeriodEnd          time.Time
	Permanent          bool
}

// PausedPage 是一页。
type PausedPage struct {
	Items []PausedItem
	Total int
}

// AdminPausedList 列暂停中、没停用的订阅（后台，最近暂停的在前）；by 为空不筛来源。
func (s *Service) AdminPausedList(ctx context.Context, by string, limit, offset int) (PausedPage, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return PausedPage{}, err
	}
	switch by {
	case "", PausedBySystem, PausedByReseller, PausedByAdmin:
	default:
		return PausedPage{}, errs.Invalid(map[string]string{"by": "来源只能是 system、reseller、admin"})
	}
	rows, err := s.repo.PausedSubscriptions(ctx, by, limit, offset)
	if err != nil {
		return PausedPage{}, subErr(err)
	}
	out := PausedPage{Items: make([]PausedItem, 0, len(rows))}
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.PlanID)
	}
	plans, err := s.catalog.PlansByIDs(ctx, ids)
	if err != nil {
		return PausedPage{}, err
	}
	for _, r := range rows {
		out.Total = r.Total
		out.Items = append(out.Items, PausedItem{
			ID: r.ID, UserID: r.UserID, PlanID: r.PlanID, Email: r.Email, PlanName: plans[r.PlanID].Name,
			Label: r.Label, Reseller: r.Reseller, PausedAt: r.PausedAt, PausedBy: r.PausedBy,
			PeriodEnd: r.PeriodEnd, Permanent: r.Permanent,
		})
	}
	return out, nil
}
