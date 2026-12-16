package repo

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/payment/model"
)

// LockProviderBatch 在行锁之前串行化换主和排序，避免反序锁行；还没有主收时也能锁住。
func (r *Repo) LockProviderBatch(ctx context.Context) error {
	return r.d.Conn(ctx).Exec("SELECT pg_advisory_xact_lock(hashtextextended('payment:provider-batch', 0))").Error
}

// LockPrimaryProvider 锁住当前未删除的主收，暂停收新单不改变角色。
func (r *Repo) LockPrimaryProvider(ctx context.Context) (model.Provider, bool, error) {
	return r.providerOne(ctx, "deleted_at IS NULL AND routing_role = ?", "primary", true)
}
