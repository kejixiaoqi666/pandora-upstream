package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/promo/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// ErrCouponInUse 表示券还被订单或核销记录引用（外键 RESTRICT 拒了物理删除），只能软删。
var ErrCouponInUse = errors.New("promo: 券已被使用，不能物理删除")

// purgeSavepoint 是 PurgeCoupon 的保存点名（常量，不拼外部输入）。
const purgeSavepoint = "promo_coupon_purge"

// CouponForUpdate 按 id 查券并加行锁。
func (r *Repo) CouponForUpdate(ctx context.Context, id uuid.UUID) (model.Coupon, bool, error) {
	var c model.Coupon
	err := r.d.Conn(ctx).Where("id = ?", id).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Coupon{}, false, nil
	}
	if err != nil {
		return model.Coupon{}, false, err
	}
	return c, true, nil
}

// PurgeCoupon 物理删除一张券（coupon_plans 随之级联）。被订单或核销记录引用时外键拒绝，
// 套在保存点里回滚到删除前，回 ErrCouponInUse，调用方的事务还能接着用（改走软删，或预检后照常结束）。调用方须在事务里。
func (r *Repo) PurgeCoupon(ctx context.Context, id uuid.UUID) error {
	if err := r.d.Savepoint(ctx, purgeSavepoint); err != nil {
		return err
	}
	err := r.d.Conn(ctx).Exec("DELETE FROM coupons WHERE id = ?", id).Error
	if err == nil {
		return nil
	}
	if rbErr := r.d.RollbackToSavepoint(ctx, purgeSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	// 引用券的外键都是 ON DELETE RESTRICT（23001）；以后加成 NO ACTION 的（23503）同样算用过
	if st := db.SQLState(err); st == db.CodeRestrict || st == db.CodeForeignKey {
		return errors.Join(ErrCouponInUse, err)
	}
	return err
}

// RollbackPurge 撤销刚刚成功的 PurgeCoupon（回到它开的保存点）：删除预检试删一次就撤回。
func (r *Repo) RollbackPurge(ctx context.Context) error {
	return r.d.RollbackToSavepoint(ctx, purgeSavepoint)
}

// SoftDeleteCoupon 软删一张券：打上删除时刻与操作人并停用（库里 coupons_deleted_paused 钉住）。已删除的不再改，回 false。
func (r *Repo) SoftDeleteCoupon(ctx context.Context, id uuid.UUID, by *uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE coupons SET deleted_at = ?, deleted_by = ?, status = 'paused', updated_at = now()
		WHERE id = ? AND deleted_at IS NULL`, at, by, id)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// CouponRefs 是一张券被引用的次数：核销记录（含已释放的）与其中仍有效的（占用中或已确认）。
type CouponRefs struct {
	Redemptions int64 `gorm:"column:redemptions"`
	Active      int64 `gorm:"column:active"`
}

// CouponRefCounts 数一张券的核销记录（一条 SQL，走 coupon_redemptions 的 coupon_id 索引）。
// 每张带券的订单下单时都会写一条核销记录，所以它就是引用这张券的订单数。
func (r *Repo) CouponRefCounts(ctx context.Context, id uuid.UUID) (CouponRefs, error) {
	var out CouponRefs
	err := r.d.Conn(ctx).Raw(`SELECT count(*) AS redemptions, count(*) FILTER (WHERE status <> 'released') AS active
		FROM coupon_redemptions WHERE coupon_id = ?`, id).Scan(&out).Error
	return out, err
}
