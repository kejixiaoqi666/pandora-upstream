package service

// 详情页一次保存（用户 2026-11-29 定，照 GVBoard 一张表单）：整张表单一个事务，各块与现值比，只写变了的块，
// 每写一块套餐 row_version 加一（与原来分块保存的审计口径一致）。用量变了直接发新版本（不再有「待发布」）；
// 勾「同时更新老用户」时经 SubscriptionSync 把在用订阅当场切到当前版本，送的流量与已用量都保留，一次性套餐不同步。

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ActionPlanSyncSubscribers 是「同时更新老用户」的审计动作（记切换的订阅数）。
const ActionPlanSyncSubscribers = "plan.sync_subscribers"

// SubscriptionSync 由 subscription 模块实现：在调用方事务里把这个订阅套餐的在用订阅切到 versionID，
// 流量主行上限按新版本写（订阅自己的流量覆盖优先），已用量与本期送的量不动；返回切换的订阅数。
type SubscriptionSync interface {
	SyncPlanVersion(ctx context.Context, planID, versionID uuid.UUID) (int, error)
}

// UseSubscriptionSync 只在启动装配时调用（不并发安全）。
func (s *Service) UseSubscriptionSync(p SubscriptionSync) { s.subSync = p }

// SaveResult 是一次保存的结果：保存后的详情与当场切到新版本的订阅数。
type SaveResult struct {
	Detail PlanDetail
	Synced int
}

// SavePlan 详情页一次保存（见文件头）。
func (s *Service) SavePlan(ctx context.Context, planID uuid.UUID, in PlanSave) (SaveResult, error) {
	if err := checkExpected(in.ExpectedRowVersion); err != nil {
		return SaveResult{}, err
	}
	fields := map[string]string{}
	prepareBasic(&in.Name, &in.Description, fields)
	validateUsage(in.Usage, fields)
	validatePoolIDs(in.PoolIDs, fields)
	if in.Reset != nil {
		validateReset(in.Reset.Price, in.Reset.Limit, fields)
	}
	var synced int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		synced = 0
		cur, err := s.lockEditablePlan(ctx, planID, in.ExpectedRowVersion)
		if err != nil {
			return err
		}
		validateSales(cur.Kind, &in.Sales, fields)
		validatePrices(cur.Kind, in.Tiers, in.OneTime, fields)
		validateBoosts(cur.Kind, in.Boosts, fields)
		if in.UpdateExisting && cur.Kind != KindSubscription {
			fields["update_existing"] = "只有订阅套餐能同步老用户"
		}
		if err := invalid(fields); err != nil {
			return err
		}
		before, err := s.loadDetail(ctx, planID)
		if err != nil {
			return err
		}
		rv, err := s.saveBlocksTx(ctx, cur, before, in)
		if err != nil {
			return err
		}
		if !in.UpdateExisting {
			return nil
		}
		synced, err = s.syncSubscribersTx(ctx, planID, rv)
		return err
	})
	if err != nil {
		return SaveResult{}, catalogErr(err)
	}
	d, err := s.GetPlan(ctx, planID)
	if err != nil {
		return SaveResult{}, err
	}
	return SaveResult{Detail: d, Synced: synced}, nil
}

// saveBlocksTx 按块写变了的部分，返回最后的 row_version。顺序有讲究：价格、线路在发布之前（发布要求有在售价，
// 首次上架还要过线路检查）。
func (s *Service) saveBlocksTx(ctx context.Context, cur model.Plan, before PlanDetail, in PlanSave) (int64, error) {
	rv := in.ExpectedRowVersion
	var err error
	if in.Name != cur.Name || !samePtr(in.Description, cur.Description) {
		if rv, err = s.basicTx(ctx, cur, rv, in.Name, in.Description); err != nil {
			return 0, err
		}
	}
	if salesChanged(before.Plan, in.Sales) {
		if rv, err = s.salesTx(ctx, cur, rv, in.Sales); err != nil {
			return 0, err
		}
	}
	if resetChanged(cur, in.Reset) {
		if rv, err = s.resetTx(ctx, cur, rv, in.Reset); err != nil {
			return 0, err
		}
	}
	if boostsChanged(before.Boosts, in.Boosts) {
		if rv, err = s.boostsTx(ctx, cur, rv, in.Boosts); err != nil {
			return 0, err
		}
	}
	if rv, err = s.pricesTx(ctx, cur, rv, in.Tiers, in.OneTime); err != nil {
		return 0, err
	}
	if rv, err = s.poolsTx(ctx, cur, rv, in.PoolIDs); err != nil {
		return 0, err
	}

	draftID := before.DraftVersionID
	if usageChanged(before.PlanUsage, in.Usage) {
		vid, next, err := s.usageTx(ctx, cur, rv, in.Usage)
		if err != nil {
			return 0, err
		}
		rv, draftID = next, &vid
		// 已上架的套餐改用量直接发布成新版本：新购立即用新用量，老用户下个周期切（或这次勾了同步就当场切）
		if cur.CurrentVersionID != nil {
			if err := s.publishTx(ctx, cur.ID, vid, rv); err != nil {
				return 0, err
			}
			rv++
		}
	}
	if in.Publish && cur.CurrentVersionID == nil {
		if draftID == nil {
			return 0, errs.Newf(errs.Conflict, "套餐没有可发布的草稿版本")
		}
		if err := s.publishTx(ctx, cur.ID, *draftID, rv); err != nil {
			return 0, err
		}
		rv++
	}
	return rv, nil
}

// syncSubscribersTx 把在用订阅切到套餐当前版本并写审计；套餐还没上架回 422。
func (s *Service) syncSubscribersTx(ctx context.Context, planID uuid.UUID, rv int64) (int, error) {
	if s.subSync == nil {
		return 0, errs.Newf(errs.Unavailable, "订阅模块未装配，暂时不能同步老用户")
	}
	p, found, err := s.repo.PlanByID(ctx, planID, repo.NoLock)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, ErrNotFound
	}
	if p.CurrentVersionID == nil {
		return 0, errs.Invalid(map[string]string{"update_existing": "套餐还没上架，没有老用户可同步"})
	}
	n, err := s.subSync.SyncPlanVersion(ctx, planID, *p.CurrentVersionID)
	if err != nil {
		return 0, err
	}
	return n, s.writeAudit(ctx, ActionPlanSyncSubscribers, ResourcePlan, planID, map[string]any{
		"after": map[string]any{"row_version": rv, "version_id": *p.CurrentVersionID, "subscriptions": n},
	})
}

// salesChanged 判断表单里的销售设置（已经 validateSales 规整过）与套餐现值是否不同。
func salesChanged(cur Plan, in SalesInput) bool {
	return cur.Visibility != in.Visibility ||
		cur.AllowNewPurchase != in.AllowNewPurchase ||
		cur.AllowRenewal != in.AllowRenewal ||
		cur.AllowUpgrade != in.AllowUpgrade ||
		cur.Recommended != in.Recommended ||
		!uuidSlicesEqualSet(cur.VisibleGroupIDs, salesGroups(in))
}
