package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 本文件是账号行为判定相关表（每日拉取、规则命中、账号判定）的访问；案件与快照在 cases.go。

// UpsertPullDaily 写一批每日拉取汇总：同一用户同一天已有就覆盖（作业每次重算当天和昨天）。
func (r *Repo) UpsertPullDaily(ctx context.Context, rows []model.PullDaily) error {
	if len(rows) == 0 {
		return nil
	}
	return r.d.Conn(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "day"}},
		DoUpdates: clause.AssignmentColumns([]string{"pulls", "failures", "ips"}),
	}).CreateInBatches(rows, 500).Error
}

// PullDailyOf 读一个用户 since 之后（含）每天的拉取汇总，日期从旧到新。
func (r *Repo) PullDailyOf(ctx context.Context, userID uuid.UUID, since time.Time) ([]model.PullDaily, error) {
	var rows []model.PullDaily
	err := r.d.Conn(ctx).Where("user_id = ? AND day >= ?", userID, since).Order("day").Find(&rows).Error
	return rows, err
}

// LatestPullDay 返回已汇总的最晚日期；一天都没汇总过返回零值。
func (r *Repo) LatestPullDay(ctx context.Context) (time.Time, error) {
	var row struct {
		Latest *time.Time `gorm:"column:latest"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT max(day) AS latest FROM guard_pull_daily`).Scan(&row).Error; err != nil || row.Latest == nil {
		return time.Time{}, err
	}
	return *row.Latest, nil
}

// ReplaceRuleHits 用这一轮的结果替换一批用户的规则命中与判定。
// 规则命中只写有变化的行（实测整批删了重插让这张两千多行的表涨到几十 MB）：这一轮不再命中的删掉；
// 新命中的插入；还在命中的只在分数或证据变了、或 last_seen 已经旧过 ruleHitRefresh 时才更新（first_seen 不动）。
// last_seen 只给过期清理（PurgeStaleBehavior，按 behaviorWindow）用，精确到 ruleHitRefresh 足够。
// 人工复核标记（review 三列）跟着旧判定行走，新判定行沿用；没被判定的用户其判定行删掉。
// 要在事务里调：旧判定行读时加行锁（按 user_id 排序取锁），读完到删之间管理员的复核写不进来，不会被这一轮覆盖丢掉。
func (r *Repo) ReplaceRuleHits(ctx context.Context, evaluated []uuid.UUID, hits []model.RuleHit, verdicts []model.Verdict) error {
	if len(evaluated) == 0 {
		return nil
	}
	c := r.d.Conn(ctx)
	var old []model.Verdict
	if err := c.Clauses(clause.Locking{Strength: "UPDATE"}).Where("user_id IN ?", evaluated).Order("user_id").Find(&old).Error; err != nil {
		return err
	}
	review := make(map[uuid.UUID]model.Verdict, len(old))
	for _, v := range old {
		if v.Review != nil {
			review[v.UserID] = v
		}
	}
	var activeCanaryUsers []uuid.UUID
	if err := c.Model(&model.CanaryBindingRow{}).
		Distinct("user_id").
		Where("user_id IN ? AND retired = false AND status IN ('observing', 'confirmed_insider')", evaluated).
		Pluck("user_id", &activeCanaryUsers).Error; err != nil {
		return err
	}
	hasActiveCanary := make(map[uuid.UUID]bool, len(activeCanaryUsers))
	for _, uid := range activeCanaryUsers {
		hasActiveCanary[uid] = true
	}
	var oldHits []model.RuleHit
	if err := c.Select("user_id", "rule_code").Where("user_id IN ?", evaluated).Find(&oldHits).Error; err != nil {
		return err
	}
	keep := make(map[[2]string]struct{}, len(hits))
	for _, h := range hits {
		keep[[2]string{h.UserID.String(), h.RuleCode}] = struct{}{}
	}
	var gone [][]any
	for _, h := range oldHits {
		if _, ok := keep[[2]string{h.UserID.String(), h.RuleCode}]; !ok {
			gone = append(gone, []any{h.UserID, h.RuleCode})
		}
	}
	for start := 0; start < len(gone); start += 500 {
		if err := c.Where("(user_id, rule_code) IN ?", gone[start:min(start+500, len(gone))]).Delete(&model.RuleHit{}).Error; err != nil {
			return err
		}
	}
	if len(hits) > 0 {
		if err := c.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "rule_code"}},
			DoUpdates: clause.AssignmentColumns([]string{"score", "evidence", "last_seen"}),
			Where: clause.Where{Exprs: []clause.Expression{clause.Expr{
				SQL: "guard_rule_hits.score IS DISTINCT FROM excluded.score OR guard_rule_hits.evidence IS DISTINCT FROM excluded.evidence" +
					" OR guard_rule_hits.last_seen < excluded.last_seen - make_interval(secs => ?)",
				Vars: []any{ruleHitRefresh.Seconds()},
			}}},
		}).CreateInBatches(hits, 500).Error; err != nil {
			return err
		}
	}
	if err := c.Where("user_id IN ?", evaluated).Delete(&model.Verdict{}).Error; err != nil {
		return err
	}
	now := time.Now().UTC()
	for i := range verdicts {
		uid := verdicts[i].UserID
		if o, ok := review[uid]; ok {
			verdicts[i].Review, verdicts[i].ReviewedAt, verdicts[i].ReviewedUntil = o.Review, o.ReviewedAt, o.ReviewedUntil
			if *o.Review == "confirmed" || (*o.Review == "false_positive" && (o.ReviewedUntil == nil || o.ReviewedUntil.After(now))) {
				verdicts[i].ManualReviewRequired = false
			}
		}
		if hasActiveCanary[uid] {
			verdicts[i].ManualReviewRequired = false
		}
		if verdicts[i].V2Evidence == "" {
			verdicts[i].V2Evidence = "{}"
		}
	}
	if len(verdicts) > 0 {
		return c.CreateInBatches(verdicts, 500).Error
	}
	return nil
}

// ruleHitRefresh 是还在命中、分数与证据都没变的规则命中隔多久才刷新一次 last_seen。
const ruleHitRefresh = 24 * time.Hour

// VerdictFilter 是账号判定列表的筛选。
type VerdictFilter struct {
	Verdict string // 空 = 全部
	// Pending 只要待处理的：没复核过，或误报标记已过期
	Pending       bool
	Limit, Offset int
}

const (
	pendingSQL        = "review IS NULL OR (review = 'false_positive' AND reviewed_until < ?)"
	verdictPendingSQL = "(review IS NULL OR (review = 'false_positive' AND reviewed_until < ?)) AND archive_only_note = ''"
)

// ListVerdicts 分页列账号判定，分高的在前；返回满足条件的总数。
func (r *Repo) ListVerdicts(ctx context.Context, f VerdictFilter, now time.Time) ([]model.Verdict, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Verdict{})
	if f.Verdict != "" {
		q = q.Where("verdict = ?", f.Verdict)
	}
	if f.Pending {
		q = q.Where(verdictPendingSQL, now)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Verdict
	err := q.Order("score DESC, user_id").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// CountPendingVerdicts 数待处理的判定（总览条用），按 watch / would_ban 分开。
func (r *Repo) CountPendingVerdicts(ctx context.Context, now time.Time) (watch, wouldBan int64, err error) {
	var rows []struct {
		Verdict string
		N       int64
	}
	err = r.d.Conn(ctx).Raw(`SELECT verdict, count(*) AS n FROM guard_verdicts WHERE `+verdictPendingSQL+` GROUP BY verdict`, now).Scan(&rows).Error
	for _, x := range rows {
		if x.Verdict == "would_ban" {
			wouldBan = x.N
		} else {
			watch = x.N
		}
	}
	return
}

// VerdictOf 读一个账号的判定；没有返回 nil。
func (r *Repo) VerdictOf(ctx context.Context, userID uuid.UUID) (*model.Verdict, error) {
	var v model.Verdict
	err := r.d.Conn(ctx).Where("user_id = ?", userID).Take(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &v, err
}

// HitsOf 读一个账号当前的规则命中。
func (r *Repo) HitsOf(ctx context.Context, userID uuid.UUID) ([]model.RuleHit, error) {
	return r.HitsOfUsers(ctx, []uuid.UUID{userID})
}

// HitsOfUsers 批量读一批账号的规则命中。
func (r *Repo) HitsOfUsers(ctx context.Context, ids []uuid.UUID) ([]model.RuleHit, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []model.RuleHit
	err := r.d.Conn(ctx).Where("user_id IN ?", ids).Order("score DESC, rule_code").Find(&rows).Error
	return rows, err
}

// MarkReview 给账号的判定打复核标记；账号当前没有判定行时返回 false。
func (r *Repo) MarkReview(ctx context.Context, userID uuid.UUID, review string, at, until time.Time) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.Verdict{}).Where("user_id = ?", userID).
		Updates(map[string]any{"review": review, "reviewed_at": at, "reviewed_until": until})
	return res.RowsAffected > 0, res.Error
}

// ClearReview 去掉复核标记。
func (r *Repo) ClearReview(ctx context.Context, userID uuid.UUID) error {
	return r.d.Conn(ctx).Model(&model.Verdict{}).Where("user_id = ?", userID).
		Updates(map[string]any{"review": nil, "reviewed_at": nil, "reviewed_until": nil}).Error
}

// CountRuleHitsByCode 数每条规则当前命中的账号数。
func (r *Repo) CountRuleHitsByCode(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		RuleCode string
		N        int64
	}
	if err := r.d.Conn(ctx).Raw(`SELECT rule_code, count(*) AS n FROM guard_rule_hits GROUP BY rule_code`).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, x := range rows {
		out[x.RuleCode] = x.N
	}
	return out, nil
}

// PurgeStaleBehavior 删 before 之前就没再被重算命中的规则命中与判定（账号不再拉取了）。
func (r *Repo) PurgeStaleBehavior(ctx context.Context, before time.Time) error {
	c := r.d.Conn(ctx)
	if err := c.Where("last_seen < ?", before).Delete(&model.RuleHit{}).Error; err != nil {
		return err
	}
	return c.Where("updated_at < ?", before).Delete(&model.Verdict{}).Error
}

// ListReviewQueueVerdicts 分页查询待人工审核确认（manual_review_required = true）的灰区账号判定，按外泄分与总分降序。
func (r *Repo) ListReviewQueueVerdicts(ctx context.Context, limit, offset int) ([]model.Verdict, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Verdict{}).Where("manual_review_required = true")
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Verdict
	err := q.Order("leak_score DESC, score DESC, user_id").Limit(limit).Offset(offset).Find(&rows).Error
	return rows, total, err
}

// ClearManualReviewRequired 在管理员批准入观察组或回滚后清除账号的待人工审核标记。
func (r *Repo) ClearManualReviewRequired(ctx context.Context, userID uuid.UUID) error {
	return r.d.Conn(ctx).Model(&model.Verdict{}).Where("user_id = ?", userID).
		Update("manual_review_required", false).Error
}

// AllInsiderIPs 读出全部已登记的内鬼来源 IP（供 Guard v2 风险情报匹配使用）。
func (r *Repo) AllInsiderIPs(ctx context.Context) ([]string, error) {
	var ips []string
	err := r.d.Conn(ctx).Model(&model.Insider{}).Where("kind = 'ip'").Pluck("value", &ips).Error
	return ips, err
}
