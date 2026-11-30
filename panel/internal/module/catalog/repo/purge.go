package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrPlanInUse 表示套餐、它的版本或价格还被别的表引用（purge_plan 抛 PL001）。
	ErrPlanInUse = errors.New("catalog: 套餐已被使用，不能删除")
	// ErrPlanIsTrial 表示套餐是注册试用套餐（purge_plan 抛 PL002）。
	ErrPlanIsTrial = errors.New("catalog: 套餐是注册试用套餐，不能删除")
)

// purgeSavepoint 是 PurgePlan 的保存点名（常量，不拼外部输入）。
const purgeSavepoint = "catalog_plan_purge"

// PurgePlan 调库函数 purge_plan(套餐)：物理删掉从没用过的套餐及其版本、价格、额度、权益、权限组、可见组、加油包档位。
// 函数是 SECURITY DEFINER，自己对套餐行加锁并按外键逐条核对引用（见 00175）；调用方须在事务里。
// 套在保存点里：被拒（用过、试用套餐）时回滚到保存点，调用方的事务还能接着用（改走软删，或预检后照常结束）。
func (r *Repo) PurgePlan(ctx context.Context, id uuid.UUID) error {
	if err := r.d.Savepoint(ctx, purgeSavepoint); err != nil {
		return err
	}
	err := r.d.Conn(ctx).Exec("SELECT purge_plan(?)", id).Error
	if err == nil {
		return nil
	}
	if rbErr := r.d.RollbackToSavepoint(ctx, purgeSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	switch db.SQLState(err) {
	case "PL001":
		return errors.Join(ErrPlanInUse, err)
	case "PL002":
		return errors.Join(ErrPlanIsTrial, err)
	}
	return mapErr(err)
}

// RollbackPurge 撤销刚刚成功的 PurgePlan（回到它开的保存点）：删除预检试删一次就撤回。
func (r *Repo) RollbackPurge(ctx context.Context) error {
	return r.d.RollbackToSavepoint(ctx, purgeSavepoint)
}

// SoftDeletePlan 软删一个套餐：打上删除时刻与操作人，同时关掉新购、续费、换入并隐藏（库里 plans_deleted_closed 钉住）。
// 已删除的不再改，回 false。
func (r *Repo) SoftDeletePlan(ctx context.Context, id uuid.UUID, by *uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE plans SET deleted_at = ?, deleted_by = ?, visibility = 'hidden', recommended = false,
		allow_new_purchase = false, allow_renewal = false, allow_upgrade = false,
		row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND deleted_at IS NULL`, at, by, id)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}
