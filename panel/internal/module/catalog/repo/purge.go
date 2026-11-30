package repo

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrPlanInUse 表示套餐、它的版本或价格还被别的表引用（purge_plan 抛 PL001）。
	ErrPlanInUse = errors.New("catalog: 套餐已被使用，不能删除")
	// ErrPlanIsTrial 表示套餐是注册试用套餐（purge_plan 抛 PL002）。
	ErrPlanIsTrial = errors.New("catalog: 套餐是注册试用套餐，不能删除")
)

// PurgePlan 调库函数 purge_plan(套餐)：物理删掉从没用过的套餐及其版本、价格、额度、权益、权限组、可见组、加油包档位。
// 函数是 SECURITY DEFINER，自己对套餐行加锁并按外键逐条核对引用（见 00175）；调用方须在事务里。
func (r *Repo) PurgePlan(ctx context.Context, id uuid.UUID) error {
	err := r.d.Conn(ctx).Exec("SELECT purge_plan(?)", id).Error
	switch db.SQLState(err) {
	case "PL001":
		return errors.Join(ErrPlanInUse, err)
	case "PL002":
		return errors.Join(ErrPlanIsTrial, err)
	}
	return mapErr(err)
}
