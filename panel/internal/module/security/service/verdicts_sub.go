package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 分销订阅判定的读与人工复核。判定由 RunBehavior 按订阅单独算（分销商卖出的每份订阅各算各的），这里只读、只打复核标记。

// SubVerdictView 是一份被标记的分销订阅。
type SubVerdictView struct {
	SubscriptionID uuid.UUID
	OwnerUserID    uuid.UUID
	OwnerEmail     string // 分销商账号
	Verdict        string
	Score          int
	Rules          int
	Strong         bool
	UpdatedAt      time.Time
	Review         string // confirmed / false_positive / 空
	ReviewedAt     *time.Time
	ReviewedUntil  *time.Time
	Hits           []HitView
}

func subHitViews(rows []model.SubRuleHit) []HitView {
	hits := make([]model.RuleHit, 0, len(rows))
	for _, h := range rows {
		hits = append(hits, model.RuleHit{RuleCode: h.RuleCode, Score: h.Score, Evidence: h.Evidence, FirstSeen: h.FirstSeen, LastSeen: h.LastSeen})
	}
	return hitViews(hits)
}

// ListSubVerdicts 分页列被标记的分销订阅，分高的在前。pending 为真只要待处理的（没复核过，或误报标记已过期）。
func (s *Service) ListSubVerdicts(ctx context.Context, verdict string, pending bool, limit, offset int) ([]SubVerdictView, int64, error) {
	if verdict != "" && verdict != VerdictWatch && verdict != VerdictWouldBan {
		return nil, 0, errs.Invalid(map[string]string{"verdict": "只能是 watch 或 would_ban"})
	}
	rows, total, err := s.repo.ListSubVerdicts(ctx, repoVerdictFilter(verdict, pending, limit, offset), s.clock())
	if err != nil {
		return nil, 0, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	owners := make([]uuid.UUID, 0, len(rows))
	for _, v := range rows {
		ids = append(ids, v.SubscriptionID)
		owners = append(owners, v.OwnerUserID)
	}
	hits, err := s.repo.SubHitsOf(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	hitsOf := map[uuid.UUID][]model.SubRuleHit{}
	for _, h := range hits {
		hitsOf[h.SubscriptionID] = append(hitsOf[h.SubscriptionID], h)
	}
	emails := s.emailsOf(ctx, owners)
	out := make([]SubVerdictView, 0, len(rows))
	for _, v := range rows {
		vv := SubVerdictView{
			SubscriptionID: v.SubscriptionID, OwnerUserID: v.OwnerUserID, OwnerEmail: emails[v.OwnerUserID],
			Verdict: v.Verdict, Score: v.Score, Rules: v.Rules, Strong: v.Strong, UpdatedAt: v.UpdatedAt,
			ReviewedAt: v.ReviewedAt, ReviewedUntil: v.ReviewedUntil, Hits: subHitViews(hitsOf[v.SubscriptionID]),
		}
		if v.Review != nil {
			vv.Review = *v.Review
		}
		out = append(out, vv)
	}
	return out, total, nil
}

// ReviewSubVerdict 给分销订阅的判定打复核标记（confirmed 属实 / false_positive 误报）或清除（空串）。订阅当前没有判定时回 404。
func (s *Service) ReviewSubVerdict(ctx context.Context, subID uuid.UUID, review string) error {
	if review != CaseConfirmed && review != CaseFalsePositive && review != "" {
		return errs.Invalid(map[string]string{"review": "只能是 confirmed、false_positive，或空（清除标记）"})
	}
	now := s.clock()
	// 标记与审计同一个事务：审计写不进去，标记也不落库
	return s.inTx(ctx, func(ctx context.Context) error {
		var ok bool
		var err error
		switch review {
		case CaseConfirmed:
			ok, err = s.repo.MarkSubReview(ctx, subID, CaseConfirmed, now, now.Add(100*365*24*time.Hour))
		case CaseFalsePositive:
			ok, err = s.repo.MarkSubReview(ctx, subID, CaseFalsePositive, now, now.Add(falsePositiveFor))
		default:
			ok, err = s.repo.ClearSubReview(ctx, subID)
		}
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		id := subID
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionVerdictMark, ResourceType: "subscription", ResourceID: &id, Data: map[string]any{"review": review}})
	})
}
