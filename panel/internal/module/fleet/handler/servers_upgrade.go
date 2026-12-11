package handler

// 批量在线升级接口：POST /v1/servers/upgrade。带 instance_ids 时只升这几台机器（按机器升级），不带就升所列服务器下每台能升的。

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type serverUpgradeRequest struct {
	ServerIDs []string `json:"server_ids"`
	// InstanceIDs 可选：只升这几台机器（须在所列服务器下）
	InstanceIDs []string `json:"instance_ids"`
}

type serverUpgradeResultResponse struct {
	ServerID uuid.UUID `json:"server_id"`
	OK       bool      `json:"ok"`
	Reason   *string   `json:"reason"` // 已下发时 null，否则是原因码
}

type serverUpgradeResponse struct {
	TargetVersion string                        `json:"target_version"`
	Results       []serverUpgradeResultResponse `json:"results"` // 恒为数组，不为 null
}

func serverUpgradeFrom(b service.UpgradeBatch) serverUpgradeResponse {
	out := make([]serverUpgradeResultResponse, 0, len(b.Results))
	for _, r := range b.Results {
		out = append(out, serverUpgradeResultResponse{
			ServerID: r.ServerID,
			OK:       r.OK,
			Reason:   reasonOrNil(r.Reason),
		})
	}
	return serverUpgradeResponse{TargetVersion: b.TargetVersion, Results: out}
}

// reasonOrNil：已下发时原因码为空，响应里写 null。
func reasonOrNil(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func (h *Handler) upgradeServers(c *gin.Context) {
	var req serverUpgradeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(req.ServerIDs))
	for _, raw := range req.ServerIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"server_ids": "服务器 ID 格式不正确"}))
			return
		}
		ids = append(ids, id)
	}
	// 显式给了空的机器名单：拒绝，不当成「升整台服务器」（那样会重启没选中的机器）
	if req.InstanceIDs != nil && len(req.InstanceIDs) == 0 {
		httpx.Fail(c, errs.Invalid(map[string]string{"instance_ids": "至少选一台机器，或不带这个字段升整台服务器"}))
		return
	}
	instances := make([]uuid.UUID, 0, len(req.InstanceIDs))
	for _, raw := range req.InstanceIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"instance_ids": "机器 ID 格式不正确"}))
			return
		}
		instances = append(instances, id)
	}
	batch, err := h.svc.RequestUpgrades(c.Request.Context(), ids, instances)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, serverUpgradeFrom(batch))
}
