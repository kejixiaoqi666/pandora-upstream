package service

// 版本承载用量（流量配额、设备数、连接数上限、限速）；改用量写进草稿（没有就新建，权益从当前版本复制），
// 发布即冻结并成为当前版本：新购用新版本，订阅老用户在下个周期切换（subscription 的周期滚动做），
// 保存时勾了「同时更新老用户」就当场切（plan_save.go）；一次性老用户不受影响。

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// writeUsageTx 把用量写入草稿版本（权益与流量配额一并替换）。
func (s *Service) writeUsageTx(ctx context.Context, kind, reset string, versionID uuid.UUID, usage UsageInput, ents []model.Entitlement) error {
	ok, err := s.repo.UpdateVersionUsage(ctx, versionID, usage.MaxDevices, usage.MaxConns, usage.ThrottleKbps)
	if err != nil {
		return err
	}
	if !ok {
		return errs.Newf(errs.Conflict, "只有未发布的草稿版本可以修改")
	}
	if ents == nil {
		ents = []model.Entitlement{}
	}
	for i := range ents {
		ents[i].ID = uuid.Nil
	}
	if err := s.repo.ReplaceVersionChildren(ctx, versionID, ents, quotaModels(trafficQuotas(kind, reset, usage.TrafficBytes))); err != nil {
		return err
	}
	s.catalogChanged(ctx, rtTableVersions, realtime.OpUpdate, versionID)
	return nil
}

// usageTx 在调用方事务里改用量：写入草稿版本（没有则新建，权益从当前版本复制），不发布；输入已校验、套餐已锁。
// 返回草稿版本 id 与推进后的 row_version。
func (s *Service) usageTx(ctx context.Context, cur model.Plan, expected int64, usage UsageInput) (uuid.UUID, int64, error) {
	planID := cur.ID
	drafts, err := s.repo.DraftVersionIDs(ctx, []uuid.UUID{planID})
	if err != nil {
		return uuid.Nil, 0, err
	}
	var vid uuid.UUID
	var ents []model.Entitlement
	if draftID, ok := drafts[planID]; ok {
		vid = draftID
		entMap, err := s.repo.Entitlements(ctx, []uuid.UUID{vid})
		if err != nil {
			return uuid.Nil, 0, err
		}
		ents = entMap[vid]
	} else {
		var createdBy *uuid.UUID
		if p, ok := authn.From(ctx); ok && p.UserID != uuid.Nil {
			id := p.UserID
			createdBy = &id
		}
		v, err := s.repo.InsertNextVersion(ctx, planID, createdBy)
		if err != nil {
			if errors.Is(err, repo.ErrDuplicate) {
				return uuid.Nil, 0, errs.Newf(errs.Conflict, "该套餐已有未发布的草稿版本")
			}
			return uuid.Nil, 0, err
		}
		s.catalogChanged(ctx, rtTableVersions, realtime.OpInsert, v.ID)
		vid = v.ID
		if cur.CurrentVersionID != nil {
			entMap, err := s.repo.Entitlements(ctx, []uuid.UUID{*cur.CurrentVersionID})
			if err != nil {
				return uuid.Nil, 0, err
			}
			ents = entMap[*cur.CurrentVersionID]
		}
	}
	if err := s.writeUsageTx(ctx, cur.Kind, cur.TrafficReset, vid, usage, ents); err != nil {
		return uuid.Nil, 0, err
	}
	next, err := s.bumpPlanRow(ctx, planID, expected)
	if err != nil {
		return uuid.Nil, 0, err
	}
	return vid, next, s.writeAudit(ctx, ActionPlanUsage, ResourcePlan, planID, map[string]any{
		"after": map[string]any{
			"row_version":   next,
			"version_id":    vid,
			"traffic_bytes": usage.TrafficBytes,
			"max_devices":   usage.MaxDevices,
			"max_conns":     usage.MaxConns,
			"throttle_kbps": usage.ThrottleKbps,
		},
	})
}

// usageChanged 判断表单里的用量与套餐现在生效的用量（当前版本，没发布过取草稿）是否不同。
func usageChanged(cur PlanUsage, in UsageInput) bool {
	return !samePtr(cur.TrafficBytes, in.TrafficBytes) || !samePtr(cur.MaxDevices, in.MaxDevices) || !samePtr(cur.MaxConns, in.MaxConns) || !samePtr(cur.ThrottleKbps, in.ThrottleKbps)
}

// publishTx 发布草稿版本并设为套餐当前版本（新建即发布与一次保存共用）。
func (s *Service) publishTx(ctx context.Context, planID, versionID uuid.UUID, expected int64) error {
	plan, err := s.lockEditablePlan(ctx, planID, expected)
	if err != nil {
		return err
	}

	ver, found, err := s.repo.VersionByID(ctx, planID, versionID, repo.ForUpdate)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if ver.Status != VersionDraft {
		return errs.Newf(errs.Conflict, "只有未发布的草稿版本可以发布")
	}

	prices, err := s.repo.ActivePrices(ctx, []uuid.UUID{planID}, repo.ForShare)
	if err != nil {
		return err
	}
	if len(prices) == 0 {
		return errs.Invalid(map[string]string{"prices": "发布前至少设一档在售价格"})
	}

	// 只有首个版本（上架）要过线路检查；已有当前版本的套餐发新版本只改用量，不动线路，
	// 线路能否服务由改线路时的检查与巡检负责（用户 2026-11-16 定：不为发 80 GB 修正给内鬼组加节点）
	if s.gate != nil && plan.CurrentVersionID == nil {
		if err := s.gate.CheckPublishable(ctx, planID); err != nil {
			return err
		}
	}

	ok, err := s.repo.PublishVersion(ctx, versionID)
	if err != nil {
		return err
	}
	if !ok {
		return errs.Newf(errs.Conflict, "只有未发布的草稿版本可以发布")
	}
	s.catalogChanged(ctx, rtTableVersions, realtime.OpUpdate, versionID)

	ok, err = s.repo.ActivateVersion(ctx, planID, versionID, expected)
	if err != nil {
		return err
	}
	if !ok {
		return rowConflict("套餐", plan.RowVersion)
	}
	s.catalogChanged(ctx, rtTablePlans, realtime.OpUpdate, planID)

	return s.writeAudit(ctx, ActionVersionPublish, ResourcePlanVersion, versionID, map[string]any{
		"before": map[string]any{
			"plan_row_version":   expected,
			"current_version_id": plan.CurrentVersionID,
			"plan_status":        plan.Status,
		},
		"after": map[string]any{
			"plan_id":          planID,
			"plan_row_version": expected + 1,
			"version":          ver.Version,
		},
	})
}
