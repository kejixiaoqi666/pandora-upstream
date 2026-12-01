package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// ErrProviderInUse 表示渠道还被支付意图、收款或回调事件引用（外键 RESTRICT 拒了物理删除），只能软删。
var ErrProviderInUse = errors.New("payment: 渠道已被使用，不能物理删除")

// purgeProviderSavepoint 是 PurgeProvider 的保存点名（常量，不拼外部输入）。
const purgeProviderSavepoint = "payment_provider_purge"

// PurgeProvider 物理删除一个渠道。有过支付意图、收款或回调事件的，外键拒绝，套在保存点里回滚到删除前，
// 回 ErrProviderInUse，调用方的事务还能接着用（改走软删，或预检后照常结束）。调用方须在事务里。
func (r *Repo) PurgeProvider(ctx context.Context, id uuid.UUID) error {
	if err := r.d.Savepoint(ctx, purgeProviderSavepoint); err != nil {
		return err
	}
	err := r.d.Conn(ctx).Exec("DELETE FROM payment_providers WHERE id = ?", id).Error
	if err == nil {
		return nil
	}
	if rbErr := r.d.RollbackToSavepoint(ctx, purgeProviderSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	// 引用渠道的外键都是 ON DELETE RESTRICT（23001）；以后加成 NO ACTION 的（23503）同样算用过
	if st := db.SQLState(err); st == db.CodeRestrict || st == db.CodeForeignKey {
		return errors.Join(ErrProviderInUse, err)
	}
	return mapErr(err)
}

// RollbackPurgeProvider 撤销刚刚成功的 PurgeProvider（回到它开的保存点）：删除预检试删一次就撤回。
func (r *Repo) RollbackPurgeProvider(ctx context.Context) error {
	return r.d.RollbackToSavepoint(ctx, purgeProviderSavepoint)
}

// LockProviderForDelete 按代码读一行并 FOR UPDATE：删除与删除预检用，挡住同时插进来引用它的意图、收款与事件
// （它们的外键检查要 KEY SHARE，与 FOR UPDATE 冲突、与 NO KEY UPDATE 不冲突）。
func (r *Repo) LockProviderForDelete(ctx context.Context, code string) (model.Provider, bool, error) {
	var rows []model.Provider
	if err := r.d.Conn(ctx).Where("code = ?", code).Limit(1).Clauses(clause.Locking{Strength: "UPDATE"}).Find(&rows).Error; err != nil {
		return model.Provider{}, false, err
	}
	if len(rows) == 0 {
		return model.Provider{}, false, nil
	}
	return rows[0], true, nil
}

// SoftDeleteProvider 软删一个渠道：打上删除时刻与操作人并停收新单（库里 payment_providers_deleted_closed 钉住）。
// 「启用」不动：在途的支付、迟到款、退款回调照常按这把密钥核对入账。已删除的不再改，回 false。
func (r *Repo) SoftDeleteProvider(ctx context.Context, id uuid.UUID, by *uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE payment_providers SET deleted_at = ?, deleted_by = ?, accepting_new = false, updated_at = now()
		WHERE id = ? AND deleted_at IS NULL`, at, by, id)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ProviderRefs 是一个渠道被引用的数量：支付意图（其中还在等付款的）、成功收款、回调事件。
type ProviderRefs struct {
	Intents        int64 `gorm:"column:intents"`
	PendingIntents int64 `gorm:"column:pending_intents"`
	Payments       int64 `gorm:"column:payments"`
	Events         int64 `gorm:"column:events"`
}

// ProviderRefCounts 数一个渠道的引用（一条 SQL，各子查询走 provider_id 打头的索引）。
func (r *Repo) ProviderRefCounts(ctx context.Context, id uuid.UUID) (ProviderRefs, error) {
	var out ProviderRefs
	err := r.d.Conn(ctx).Raw(`SELECT
		(SELECT count(*) FROM payment_intents WHERE provider_id = @id) AS intents,
		(SELECT count(*) FROM payment_intents WHERE provider_id = @id AND status = 'requires_action') AS pending_intents,
		(SELECT count(*) FROM payments WHERE provider_id = @id) AS payments,
		(SELECT count(*) FROM payment_events WHERE provider_id = @id) AS events`,
		map[string]any{"id": id}).Scan(&out).Error
	return out, mapErr(err)
}

// KeyShareProvider 给渠道行加 FOR KEY SHARE 并持到提交：与删渠道的 FOR UPDATE 互斥（删除提交后再读就是已删除、停收新单），
// 与后台改渠道的 FOR NO KEY UPDATE 相容，不让发起支付等后台编辑。
func (r *Repo) KeyShareProvider(ctx context.Context, code string) error {
	return r.d.Conn(ctx).Exec("SELECT 1 FROM payment_providers WHERE code = ? FOR KEY SHARE", code).Error
}
