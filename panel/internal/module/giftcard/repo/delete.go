package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// ErrTemplateInUse 表示模板还被批次、卡密或兑换记录引用（外键 RESTRICT 拒了物理删除），只能软删。
var ErrTemplateInUse = errors.New("giftcard: 模板已被使用，不能物理删除")

// purgeSavepoint 是 PurgeTemplate 的保存点名（常量，不拼外部输入）。
const purgeSavepoint = "giftcard_template_purge"

// PurgeTemplate 物理删除一个模板（盲盒奖池 gift_card_prizes 随之级联）。生成过卡密、批次或兑换的，外键拒绝，
// 套在保存点里回滚到删除前，回 ErrTemplateInUse，调用方的事务还能接着用（改走软删，或预检后照常结束）。调用方须在事务里。
func (r *Repo) PurgeTemplate(ctx context.Context, id uuid.UUID) error {
	if err := r.d.Savepoint(ctx, purgeSavepoint); err != nil {
		return err
	}
	err := r.d.Conn(ctx).Exec("DELETE FROM gift_card_templates WHERE id = ?", id).Error
	if err == nil {
		return nil
	}
	if rbErr := r.d.RollbackToSavepoint(ctx, purgeSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	// 引用模板的外键都是 ON DELETE RESTRICT（23001）；以后加成 NO ACTION 的（23503）同样算用过
	if st := db.SQLState(err); st == db.CodeRestrict || st == db.CodeForeignKey {
		return errors.Join(ErrTemplateInUse, err)
	}
	return mapErr(err)
}

// RollbackPurge 撤销刚刚成功的 PurgeTemplate（回到它开的保存点）：删除预检试删一次就撤回。
func (r *Repo) RollbackPurge(ctx context.Context) error {
	return r.d.RollbackToSavepoint(ctx, purgeSavepoint)
}

// SoftDeleteTemplate 软删一个模板：打上删除时刻与操作人并归档（库里 gift_card_templates_deleted_archived 钉住）。
// 已删除的不再改，回 false。
func (r *Repo) SoftDeleteTemplate(ctx context.Context, id uuid.UUID, by uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE gift_card_templates SET deleted_at = ?, deleted_by = ?, status = 'archived', updated_at = now()
		WHERE id = ? AND deleted_at IS NULL`, at, by, id)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// TemplateRefs 是一个模板被引用的数量：批次、卡密与其中已兑换的。
type TemplateRefs struct {
	Batches  int64 `gorm:"column:batches"`
	Codes    int64 `gorm:"column:codes"`
	Redeemed int64 `gorm:"column:redeemed"`
}

// TemplateRefCounts 数一个模板的批次、卡密与兑换（一条 SQL，三个子查询各走 template_id 上的索引）。
func (r *Repo) TemplateRefCounts(ctx context.Context, id uuid.UUID) (TemplateRefs, error) {
	var out TemplateRefs
	err := r.d.Conn(ctx).Raw(`SELECT
		(SELECT count(*) FROM gift_card_batches WHERE template_id = @id) AS batches,
		(SELECT count(*) FROM gift_card_codes WHERE template_id = @id) AS codes,
		(SELECT count(*) FROM gift_card_redemptions WHERE template_id = @id) AS redeemed`,
		map[string]any{"id": id}).Scan(&out).Error
	return out, mapErr(err)
}
