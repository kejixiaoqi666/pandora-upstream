// Package repo 是 reseller 模块唯一使用 GORM 的数据访问层。
package repo

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// Repo 是 reseller 相关表的 GORM 访问入口。
type Repo struct{ d *db.DB }

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }

// ErrPendingExists 是本人已有一条待审的申请（reseller_applications_one_pending）。
var ErrPendingExists = errors.New("reseller: 已有待审申请")

// constraintErrs 把约束违例翻译成本模块哨兵（统一做法见 internal/pkg/db/constraint.go）。
var constraintErrs = db.ConstraintErrors{ByName: map[string]error{
	"reseller_applications_one_pending": ErrPendingExists,
	"reseller_shop_claim":               ErrShopClaim,
	"reseller_storefronts_code_key":     ErrStorefrontCode,
}}

// mapErr 把约束违例翻译成本模块哨兵，并包住原错误。
func mapErr(err error) error { return constraintErrs.Map(err) }

// CreateApplication 插入一条待审申请。
func (r *Repo) CreateApplication(ctx context.Context, a *model.Application) error {
	return mapErr(r.d.Conn(ctx).Create(a).Error)
}

// LatestApplication 取本人最近一条申请；没有返回 false。走 reseller_applications_user_idx。
func (r *Repo) LatestApplication(ctx context.Context, userID uuid.UUID) (model.Application, bool, error) {
	var a model.Application
	err := r.d.Conn(ctx).Where("user_id = ?", userID).Order("created_at DESC, id DESC").Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Application{}, false, nil
	}
	if err != nil {
		return model.Application{}, false, mapErr(err)
	}
	return a, true, nil
}

// LockApplication 锁住一条申请（FOR UPDATE）；没有返回 false。
func (r *Repo) LockApplication(ctx context.Context, id uuid.UUID) (model.Application, bool, error) {
	var a model.Application
	err := r.d.Conn(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Application{}, false, nil
	}
	if err != nil {
		return model.Application{}, false, mapErr(err)
	}
	return a, true, nil
}

// ReviewApplication 带旧状态条件（pending）把申请改成 approved / rejected；返回是否改到。
func (r *Repo) ReviewApplication(ctx context.Context, id uuid.UUID, status string, by uuid.UUID, at time.Time, reason *string) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.Application{}).Where("id = ? AND status = 'pending'", id).Updates(map[string]any{
		"status": status, "reviewed_by": by, "reviewed_at": at, "reject_reason": reason,
	})
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ApplicationFilter 是后台申请列表的筛选：Status 为空是全部。
type ApplicationFilter struct {
	Status string
	Limit  int
	Offset int
}

// Applications 列申请（新的在前）与总数。走 reseller_applications_status_idx。
func (r *Repo) Applications(ctx context.Context, f ApplicationFilter) ([]model.Application, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Application{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, mapErr(err)
	}
	var out []model.Application
	err := q.Order("created_at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Find(&out).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	if out == nil {
		out = []model.Application{}
	}
	return out, total, nil
}

// PendingApplications 数待审申请（后台计数角标）。
func (r *Repo) PendingApplications(ctx context.Context) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Model(&model.Application{}).Where("status = 'pending'").Count(&n).Error
	return n, mapErr(err)
}

// Reseller 取一位分销商；不是分销商返回 false。lock 为真时 FOR UPDATE。
func (r *Repo) Reseller(ctx context.Context, userID uuid.UUID, lock bool) (model.Reseller, bool, error) {
	var m model.Reseller
	q := r.d.Conn(ctx)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := q.Where("user_id = ?", userID).Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Reseller{}, false, nil
	}
	if err != nil {
		return model.Reseller{}, false, mapErr(err)
	}
	return m, true, nil
}

// UpsertReseller 审核通过时建分销商行，专属折扣与每天上限按这次审核填的写（nil = 跟统一）；已有（以前通过过、后来暂停的）
// 就改回 active 并更新审核人、时刻、折扣与上限，品牌名与备注保留。
func (r *Repo) UpsertReseller(ctx context.Context, userID, by uuid.UUID, at time.Time, discountBP, dailyLimit *int) error {
	err := r.d.Conn(ctx).Exec(`
		INSERT INTO resellers (user_id, status, approved_by, approved_at, updated_at, discount_bp, daily_limit)
		VALUES (?, 'active', ?, ?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET status = 'active', approved_by = EXCLUDED.approved_by,
		       approved_at = EXCLUDED.approved_at, updated_at = EXCLUDED.updated_at,
		       discount_bp = EXCLUDED.discount_bp, daily_limit = EXCLUDED.daily_limit`,
		userID, by, at, at, discountBP, dailyLimit).Error
	return mapErr(err)
}

// UpdateReseller 改分销商的若干列（status、brand_name、note），带 updated_at。
func (r *Repo) UpdateReseller(ctx context.Context, userID uuid.UUID, cols map[string]any, at time.Time) error {
	cols["updated_at"] = at
	return mapErr(r.d.Conn(ctx).Model(&model.Reseller{}).Where("user_id = ?", userID).Updates(cols).Error)
}

// SetCustomLines 改分销商的自定义线路（jsonb 字符串数组），带 updated_at。按列名的 Updates 不走 serializer，这里自己编成 JSON。
func (r *Repo) SetCustomLines(ctx context.Context, userID uuid.UUID, lines []string, at time.Time) error {
	b, err := json.Marshal(lines)
	if err != nil {
		return err
	}
	return r.UpdateReseller(ctx, userID, map[string]any{"custom_lines": gorm.Expr("?::jsonb", string(b))}, at)
}

// ResellerFilter 是后台分销商列表的筛选：Status 为空是全部。
type ResellerFilter struct {
	Status string
	Limit  int
	Offset int
}

// Resellers 列分销商（新通过的在前）与总数。表是分销商人数量级，不另加索引。
func (r *Repo) Resellers(ctx context.Context, f ResellerFilter) ([]model.Reseller, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Reseller{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, mapErr(err)
	}
	var out []model.Reseller
	err := q.Order("approved_at DESC, user_id").Limit(f.Limit).Offset(f.Offset).Find(&out).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	if out == nil {
		out = []model.Reseller{}
	}
	return out, total, nil
}

// LockAccounts 在当前事务里拿本人的挂靠账号咨询锁：同一个分销商补建账号排队，编号与挂靠不打架。
func (r *Repo) LockAccounts(ctx context.Context, userID uuid.UUID) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"SELECT pg_advisory_xact_lock(hashtextextended(?, 0))",
		"reseller:accounts:"+userID.String(),
	).Error)
}

// AllResellerIDs 列全部分销商的账号 id（不分状态；后台命令补建挂靠账号用）。
func (r *Repo) AllResellerIDs(ctx context.Context) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	err := r.d.Conn(ctx).Raw("SELECT user_id FROM resellers ORDER BY approved_at, user_id").Scan(&out).Error
	return out, mapErr(err)
}
