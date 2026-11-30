package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 本文件是分销订阅行为判定（guard_sub_rule_hits / guard_sub_verdicts）的访问，形状同 behavior.go 里账号那两张表，
// 只是主键换成订阅 id。

// ReplaceSubRuleHits 用这一轮的结果整体替换一批分销订阅的规则命中与判定；人工复核标记跟着旧判定行走。
// 要在事务里调：旧判定行读时加行锁（按 subscription_id 排序取锁），同 ReplaceRuleHits。
func (r *Repo) ReplaceSubRuleHits(ctx context.Context, evaluated []uuid.UUID, hits []model.SubRuleHit, verdicts []model.SubVerdict) error {
	if len(evaluated) == 0 {
		return nil
	}
	c := r.d.Conn(ctx)
	var old []model.SubVerdict
	if err := c.Clauses(clause.Locking{Strength: "UPDATE"}).Where("subscription_id IN ?", evaluated).Order("subscription_id").Find(&old).Error; err != nil {
		return err
	}
	review := make(map[uuid.UUID]model.SubVerdict, len(old))
	for _, v := range old {
		if v.Review != nil {
			review[v.SubscriptionID] = v
		}
	}
	var oldHits []model.SubRuleHit
	if err := c.Where("subscription_id IN ?", evaluated).Find(&oldHits).Error; err != nil {
		return err
	}
	first := make(map[[2]string]time.Time, len(oldHits))
	for _, h := range oldHits {
		first[[2]string{h.SubscriptionID.String(), h.RuleCode}] = h.FirstSeen
	}
	for i := range hits {
		if t, ok := first[[2]string{hits[i].SubscriptionID.String(), hits[i].RuleCode}]; ok {
			hits[i].FirstSeen = t
		}
	}
	if err := c.Where("subscription_id IN ?", evaluated).Delete(&model.SubRuleHit{}).Error; err != nil {
		return err
	}
	if err := c.Where("subscription_id IN ?", evaluated).Delete(&model.SubVerdict{}).Error; err != nil {
		return err
	}
	if len(hits) > 0 {
		if err := c.CreateInBatches(hits, 500).Error; err != nil {
			return err
		}
	}
	for i := range verdicts {
		if o, ok := review[verdicts[i].SubscriptionID]; ok {
			verdicts[i].Review, verdicts[i].ReviewedAt, verdicts[i].ReviewedUntil = o.Review, o.ReviewedAt, o.ReviewedUntil
		}
	}
	if len(verdicts) > 0 {
		return c.CreateInBatches(verdicts, 500).Error
	}
	return nil
}

// ListSubVerdicts 分页列分销订阅判定，分高的在前；返回满足条件的总数。
func (r *Repo) ListSubVerdicts(ctx context.Context, f VerdictFilter, now time.Time) ([]model.SubVerdict, int64, error) {
	q := r.d.Conn(ctx).Model(&model.SubVerdict{})
	if f.Verdict != "" {
		q = q.Where("verdict = ?", f.Verdict)
	}
	if f.Pending {
		q = q.Where(pendingSQL, now)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.SubVerdict
	err := q.Order("score DESC, subscription_id").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// SubHitsOf 批量读一批分销订阅的规则命中。
func (r *Repo) SubHitsOf(ctx context.Context, ids []uuid.UUID) ([]model.SubRuleHit, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []model.SubRuleHit
	err := r.d.Conn(ctx).Where("subscription_id IN ?", ids).Order("score DESC, rule_code").Find(&rows).Error
	return rows, err
}

// MarkSubReview 给分销订阅的判定打复核标记；当前没有判定行时返回 false。
func (r *Repo) MarkSubReview(ctx context.Context, subID uuid.UUID, review string, at, until time.Time) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.SubVerdict{}).Where("subscription_id = ?", subID).
		Updates(map[string]any{"review": review, "reviewed_at": at, "reviewed_until": until})
	return res.RowsAffected > 0, res.Error
}

// ClearSubReview 去掉复核标记；当前没有判定行时返回 false。
func (r *Repo) ClearSubReview(ctx context.Context, subID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.SubVerdict{}).Where("subscription_id = ?", subID).
		Updates(map[string]any{"review": nil, "reviewed_at": nil, "reviewed_until": nil})
	return res.RowsAffected > 0, res.Error
}

// CountPendingSubVerdicts 数待处理的分销订阅判定，按 watch / would_ban 分开。
func (r *Repo) CountPendingSubVerdicts(ctx context.Context, now time.Time) (watch, wouldBan int64, err error) {
	var rows []struct {
		Verdict string
		N       int64
	}
	err = r.d.Conn(ctx).Raw(`SELECT verdict, count(*) AS n FROM guard_sub_verdicts WHERE `+pendingSQL+` GROUP BY verdict`, now).Scan(&rows).Error
	for _, x := range rows {
		if x.Verdict == "would_ban" {
			wouldBan = x.N
		} else {
			watch = x.N
		}
	}
	return
}

// PurgeStaleSubBehavior 删 before 之前就没再被重算命中的分销订阅规则命中与判定。
func (r *Repo) PurgeStaleSubBehavior(ctx context.Context, before time.Time) error {
	c := r.d.Conn(ctx)
	if err := c.Where("last_seen < ?", before).Delete(&model.SubRuleHit{}).Error; err != nil {
		return err
	}
	return c.Where("updated_at < ?", before).Delete(&model.SubVerdict{}).Error
}
