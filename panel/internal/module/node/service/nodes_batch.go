package service

// 批量修改节点规格与服务状态。

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// NodeBatchEditMax 是一次批量修改最多的节点数。
const NodeBatchEditMax = 100

// BatchEditNodes 批量修改节点：整批一个事务，任一节点不合法整批回滚。返回改了几个节点。
// 顺序：先校验（条目、原因、Set 里给了的字段，与单个 PATCH 同一套 nodePatchPrecheck）→ 事务里按 id 升序锁住全部节点并核对版本 →
// 给了 ServingStatus 先走 BatchNodeStatus（同一事务，同一套状态机与上线前提）→ 再逐个节点用当前版本调 patchNodeTx（与单个 PATCH 同一套校验、审计与纪元）。
// 出错时错误里带是哪个节点（Fields["node_id"]）与哪个字段（原错误的 Fields 原样保留）。最后写一条 node.batch_update 审计。
func (s *Service) BatchEditNodes(ctx context.Context, in NodeBatchEdit) (int, error) {
	ids := make([]uuid.UUID, len(in.Items))
	versions := make([]int64, len(in.Items))
	want := make(map[uuid.UUID]int64, len(in.Items))
	for i, it := range in.Items {
		ids[i], versions[i] = it.ID, it.RowVersion
		want[it.ID] = it.RowVersion
	}
	sorted, ok := nodeSortedIDs(ids, versions, NodeBatchEditMax)
	if !ok {
		return 0, inventoryInvalid("items", fmt.Sprintf("必须包含 1 到 %d 个节点，ID 不重复且带 row_version", NodeBatchEditMax))
	}

	reason, err := nodeValidateReason(in.Reason)
	if err != nil {
		return 0, err
	}

	hasPatch := in.Set.PoolIDs != nil ||
		in.Set.TrafficRate != nil ||
		in.Set.Tags != nil ||
		in.Set.TrafficLimitBytes.Set ||
		in.Set.TrafficResetDay.Set ||
		in.Set.TrafficRateSchedule != nil
	hasRouteGroups := len(in.Set.RouteGroupsAdd) > 0 || len(in.Set.RouteGroupsRemove) > 0
	hasServingStatus := in.Set.ServingStatus != ""

	if !hasPatch && !hasServingStatus && !hasRouteGroups {
		return 0, inventoryInvalid("set", "至少要改一个字段")
	}

	if hasServingStatus && !ValidNodeServingStatus(in.Set.ServingStatus) {
		return 0, inventoryInvalid("serving_status", "不支持的状态")
	}

	tmpl := NodePatch{
		RowVersion:          1,
		PoolIDs:             in.Set.PoolIDs,
		TrafficRate:         in.Set.TrafficRate,
		Tags:                in.Set.Tags,
		TrafficLimitBytes:   in.Set.TrafficLimitBytes,
		TrafficResetDay:     in.Set.TrafficResetDay,
		TrafficRateSchedule: in.Set.TrafficRateSchedule,
	}
	if hasPatch {
		if err := nodePatchPrecheck(&tmpl); err != nil {
			return 0, err
		}
	}

	var fields []string
	if in.Set.PoolIDs != nil {
		fields = append(fields, "pool_ids")
	}
	if in.Set.TrafficRate != nil {
		fields = append(fields, "traffic_rate")
	}
	if in.Set.Tags != nil {
		fields = append(fields, "tags")
	}
	if in.Set.ServingStatus != "" {
		fields = append(fields, "serving_status")
	}
	if in.Set.TrafficLimitBytes.Set {
		fields = append(fields, "traffic_limit_bytes")
	}
	if in.Set.TrafficResetDay.Set {
		fields = append(fields, "traffic_reset_day")
	}
	if in.Set.TrafficRateSchedule != nil {
		fields = append(fields, "traffic_rate_schedule")
	}
	if hasRouteGroups {
		fields = append(fields, "route_groups")
		for _, a := range in.Set.RouteGroupsAdd {
			if slices.Contains(in.Set.RouteGroupsRemove, a) {
				return 0, inventoryInvalid("route_groups", "同一个路由组不能既加入又移出")
			}
		}
	}

	err = s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.repo.NodesByIDsForUpdate(ctx, sorted)
		if err != nil {
			return err
		}
		if len(rows) != len(sorted) {
			return errs.New(errs.NotFound)
		}

		for _, row := range rows {
			if row.RowVersion != want[row.ID] {
				return batchNodeErr(row.ID, row.Name, nodeVersionConflict(row.RowVersion))
			}
		}

		if hasServingStatus {
			if err := s.BatchNodeStatus(ctx, NodeStatusBatch{
				Items:         in.Items,
				ServingStatus: in.Set.ServingStatus,
				Reason:        reason,
			}); err != nil {
				return err
			}
		}

		if hasPatch {
			currentRows, err := s.repo.NodesByIDsForUpdate(ctx, sorted)
			if err != nil {
				return err
			}
			if len(currentRows) != len(sorted) {
				return errs.New(errs.NotFound)
			}
			for _, row := range currentRows {
				p := tmpl
				p.RowVersion = row.RowVersion
				if _, err := s.patchNodeTx(ctx, row.ID, p); err != nil {
					return batchNodeErr(row.ID, row.Name, err)
				}
			}
		}

		if hasRouteGroups {
			if err := s.batchNodeRouteGroups(ctx, sorted, in.Set.RouteGroupsAdd, in.Set.RouteGroupsRemove); err != nil {
				return err
			}
		}

		idsStr := make([]string, len(sorted))
		for i, id := range sorted {
			idsStr[i] = id.String()
		}

		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.batch_update",
			ResourceType: "node_set",
			Data: map[string]any{
				"count":    len(rows),
				"node_ids": idsStr,
				"fields":   fields,
				"reason":   reason,
			},
		})
	})
	if err != nil {
		return 0, err
	}

	return len(sorted), nil
}

// batchNodeErr 复制一份 *errs.Error（不改原错误：有的是包级变量），在文案前拼接节点名称，并在 Fields 里注入 node_id。
// 带内部原因（errs.Wrap）的错误原样返回：副本带不上原因，日志会丢掉真正的出错点，而内部错误本来也不给调用方看细节。
func batchNodeErr(id uuid.UUID, name string, err error) error {
	var e *errs.Error
	if !errors.As(err, &e) || errors.Unwrap(e) != nil {
		return err
	}
	fields := make(map[string]string, len(e.Fields)+1)
	for k, v := range e.Fields {
		fields[k] = v
	}
	fields["node_id"] = id.String()
	return &errs.Error{
		Code:              e.Code,
		Message:           "节点「" + name + "」：" + e.Message,
		Fields:            fields,
		RetryAfterSeconds: e.RetryAfterSeconds,
	}
}

// batchNodeRouteGroups 把这批节点加入 add、移出 remove 里的路由组：按节点现有的组算出新集合，变了的才逐个调
// SetNodeRouteGroups（同一事务，同一套存在性、悬空引用校验与纪元、审计）。节点 id 已排序、已在调用方锁住。
func (s *Service) batchNodeRouteGroups(ctx context.Context, ids, add, remove []uuid.UUID) error {
	memberRows, err := s.repo.NodeRouteGroups(ctx, ids)
	if err != nil {
		return err
	}
	was := make(map[uuid.UUID][]uuid.UUID, len(ids))
	for _, r := range memberRows {
		was[r.NodeID] = append(was[r.NodeID], r.GroupID)
	}
	rows, err := s.repo.NodesByIDsForUpdate(ctx, ids)
	if err != nil {
		return err
	}
	for _, row := range rows {
		before := normalizeIDs(was[row.ID])
		next := make([]uuid.UUID, 0, len(before)+len(add))
		for _, g := range append(slices.Clone(before), add...) {
			if !slices.Contains(remove, g) {
				next = append(next, g)
			}
		}
		next = normalizeIDs(next)
		if slices.Equal(before, next) {
			continue
		}
		if _, err := s.SetNodeRouteGroups(ctx, row.ID, row.RowVersion, next); err != nil {
			return batchNodeErr(row.ID, row.Name, err)
		}
	}
	return nil
}
