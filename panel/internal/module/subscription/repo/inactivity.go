package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// InactivityCandidate 是不活跃巡检的一个候选：生效中、没暂停、没豁免、判定起点不晚于 warnBefore。
type InactivityCandidate struct {
	ID       uuid.UUID  `gorm:"column:id"`
	UserID   uuid.UUID  `gorm:"column:user_id"`
	PlanID   uuid.UUID  `gorm:"column:plan_id"`
	Label    *string    `gorm:"column:label"`
	Reseller bool       `gorm:"column:reseller"`
	From     time.Time  `gorm:"column:check_from"`
	WarnedAt *time.Time `gorm:"column:inactivity_warned_at"`
}

// InactivityCandidates 取一页候选（按 id 游标）：status=active 且未到期、非待激活、未暂停、未豁免，
// 判定起点 coalesce(inactivity_from, created_at) 不晚于 warnBefore（预告的门槛，比暂停门槛早几天）。
func (r *Repo) InactivityCandidates(ctx context.Context, now, warnBefore time.Time, after uuid.UUID, limit int) ([]InactivityCandidate, error) {
	var out []InactivityCandidate
	err := r.d.Conn(ctx).Raw(`
SELECT id, user_id, plan_id, label, reseller, coalesce(inactivity_from, created_at) AS check_from, inactivity_warned_at
  FROM subscriptions
 WHERE status = 'active' AND current_period_end > ? AND NOT activation_pending
   AND paused_at IS NULL AND NOT inactivity_exempt
   AND coalesce(inactivity_from, created_at) <= ?
   AND id > ?
 ORDER BY id
 LIMIT ?`, now, warnBefore, after, limit).Scan(&out).Error
	return out, mapErr(err)
}

// InactivityOwner 是预览用的一行：订阅与属主。
type InactivityOwner struct {
	ID     uuid.UUID `gorm:"column:id"`
	UserID uuid.UUID `gorm:"column:user_id"`
}

// InactivityCandidateOwners 是后台预览用的候选（判定起点不晚于 cutoff），用量过滤由 service 算；量级与生效订阅数相同。
func (r *Repo) InactivityCandidateOwners(ctx context.Context, now, cutoff time.Time) ([]InactivityOwner, error) {
	var out []InactivityOwner
	err := r.d.Conn(ctx).Raw(`
SELECT id, user_id FROM subscriptions
 WHERE status = 'active' AND current_period_end > ? AND NOT activation_pending
   AND paused_at IS NULL AND NOT inactivity_exempt
   AND coalesce(inactivity_from, created_at) <= ?`, now, cutoff).Scan(&out).Error
	return out, mapErr(err)
}

// PauseSubscription 把一份没暂停的订阅标成暂停（by：system / reseller / admin）；已暂停或不存在回 false。
// system 来源额外要求仍满足巡检条件（没豁免、起点没被续费/恢复推后），防止与续费、恢复、改豁免并发时误停。
func (r *Repo) PauseSubscription(ctx context.Context, id uuid.UUID, by string, at time.Time, notAfter *time.Time) (bool, error) {
	q := `UPDATE subscriptions SET paused_at = ?, paused_by = ?, updated_at = ? WHERE id = ? AND paused_at IS NULL`
	args := []any{at, by, at, id}
	if notAfter != nil {
		q += ` AND NOT inactivity_exempt AND coalesce(inactivity_from, created_at) <= ?`
		args = append(args, *notAfter)
	}
	res := r.d.Conn(ctx).Exec(q, args...)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// ResumeSubscriptions 解除一组订阅的暂停，判定起点重置为 at、清预告；只改 paused_by 在 allowed 里的。返回实际恢复的 id。
func (r *Repo) ResumeSubscriptions(ctx context.Context, ids []uuid.UUID, allowed []string, at time.Time) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return []uuid.UUID{}, nil
	}
	var rows []struct {
		ID uuid.UUID `gorm:"column:id"`
	}
	err := r.d.Conn(ctx).Raw(`
UPDATE subscriptions
   SET paused_at = NULL, paused_by = NULL, inactivity_from = ?, inactivity_warned_at = NULL, updated_at = ?
 WHERE id IN ? AND paused_at IS NOT NULL AND paused_by IN ?
RETURNING id`, at, at, ids, allowed).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		out[i] = row.ID
	}
	return out, nil
}

// RestartInactivity 续费、延期、换套餐（含后台）、分销首次激活等「用户还要用」的动作：解除系统暂停、判定起点重置为 at、清预告。
// 分销商与后台手动的暂停不动（那是人为决定）。
func (r *Repo) RestartInactivity(ctx context.Context, id uuid.UUID, at time.Time) error {
	err := r.d.Conn(ctx).Exec(`
UPDATE subscriptions
   SET inactivity_from = ?, inactivity_warned_at = NULL,
       paused_at = CASE WHEN paused_by = 'system' THEN NULL ELSE paused_at END,
       paused_by = CASE WHEN paused_by = 'system' THEN NULL ELSE paused_by END
 WHERE id = ?`, at, id).Error
	return mapErr(err)
}

// SetInactivityExempt 改豁免；返回是否真的改了。
func (r *Repo) SetInactivityExempt(ctx context.Context, id uuid.UUID, exempt bool, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE subscriptions SET inactivity_exempt = ?, updated_at = ? WHERE id = ? AND inactivity_exempt <> ?`,
		exempt, at, id, exempt)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// MarkInactivityWarned 记下本轮已预告；已记过回 false（并发两轮只发一次）。
func (r *Repo) MarkInactivityWarned(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE subscriptions SET inactivity_warned_at = ? WHERE id = ? AND inactivity_warned_at IS NULL AND paused_at IS NULL`, at, id)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// ClearInactivityWarned 清掉本轮预告（预告后又用起来了、或改成豁免），判定起点同时重置为 at：
// 起点就是通知去重键里的轮次，不换的话同一轮再次不用时第二次预告会被去重吞掉，标记照记、3 天后照停。
func (r *Repo) ClearInactivityWarned(ctx context.Context, id uuid.UUID, at time.Time) error {
	return mapErr(r.d.Conn(ctx).Exec(
		`UPDATE subscriptions SET inactivity_warned_at = NULL, inactivity_from = ? WHERE id = ? AND inactivity_warned_at IS NOT NULL`, at, id).Error)
}

// PausedRow 是后台「已暂停」列表的一行。
type PausedRow struct {
	ID        uuid.UUID `gorm:"column:id"`
	UserID    uuid.UUID `gorm:"column:user_id"`
	Email     string    `gorm:"column:email"`
	PlanID    uuid.UUID `gorm:"column:plan_id"`
	Label     *string   `gorm:"column:label"`
	Reseller  bool      `gorm:"column:reseller"`
	PausedAt  time.Time `gorm:"column:paused_at"`
	PausedBy  string    `gorm:"column:paused_by"`
	PeriodEnd time.Time `gorm:"column:current_period_end"`
	Permanent bool      `gorm:"column:permanent"`
	Total     int       `gorm:"column:total"`
}

// PausedSubscriptions 列暂停中、没停用的订阅（最近暂停的在前），by 非空只要这个来源；走 subscriptions_paused_idx。
func (r *Repo) PausedSubscriptions(ctx context.Context, by string, limit, offset int) ([]PausedRow, error) {
	cond, args := "", []any{}
	if by != "" {
		cond, args = " AND s.paused_by = ?", append(args, by)
	}
	args = append(args, limit, offset)
	var out []PausedRow
	err := r.d.Conn(ctx).Raw(`
SELECT s.id, s.user_id, u.email, s.plan_id, s.label, s.reseller, s.paused_at, s.paused_by,
       s.current_period_end, s.permanent, count(*) OVER () AS total
  FROM subscriptions s
  JOIN users u ON u.id = s.user_id
 WHERE s.paused_at IS NOT NULL AND s.renewal_closed_at IS NULL`+cond+`
 ORDER BY s.paused_at DESC, s.id DESC
 LIMIT ? OFFSET ?`, args...).Scan(&out).Error
	return out, mapErr(err)
}
