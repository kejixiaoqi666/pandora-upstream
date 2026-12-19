package handler

// 节点端收敛的接口，只挂本机运维套接字（RegisterOps），不挂后台：
// GET / PATCH /v1/servers/rollout（设置与这一拍的结论）、PUT / DELETE /v1/servers/rollout/excluded/:id（暂不升名单）。

import (
	"sort"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type rolloutTargetResponse struct {
	ManifestSHA256 string    `json:"manifest_sha256"`
	Version        string    `json:"version"`
	Serial         uint64    `json:"serial"`
	Since          time.Time `json:"since"`
}

type rolloutExcludedResponse struct {
	ServerID uuid.UUID `json:"server_id"`
	Reason   string    `json:"reason"`
}

type rolloutMachineResponse struct {
	ServerID   uuid.UUID `json:"server_id"`
	InstanceID uuid.UUID `json:"instance_id"`
	ServerName string    `json:"server_name"`
	// Decision 是这一拍的处置：send、on_target、open、wait、skip、attention、faulty
	Decision string     `json:"decision"`
	Reason   *string    `json:"reason"` // 没有原因时 null
	Until    *time.Time `json:"until"`  // backoff、interval 到点的时刻，其余 null
	Revert   bool       `json:"revert"`
}

type rolloutResponse struct {
	Mode      string                    `json:"mode"`
	Follow    bool                      `json:"follow"`
	Target    *rolloutTargetResponse    `json:"target"`   // 没有目标时 null
	Pilots    []uuid.UUID               `json:"pilots"`   // 恒为数组
	Excluded  []rolloutExcludedResponse `json:"excluded"` // 恒为数组，按服务器 id
	UpdatedAt time.Time                 `json:"updated_at"`
	// State、Reason 是这一拍的结论；Reason 没有时 null
	State    string                   `json:"state"`
	Reason   *string                  `json:"reason"`
	Total    int                      `json:"total"`
	OnTarget int                      `json:"on_target"`
	Soaked   int                      `json:"soaked"`
	Open     int                      `json:"open"`
	Limit    int                      `json:"limit"`
	Machines []rolloutMachineResponse `json:"machines"` // 恒为数组
}

func rolloutFrom(v service.RolloutView) rolloutResponse {
	cfg, plan := v.Config, v.Plan
	out := rolloutResponse{
		Mode: cfg.Mode, Follow: cfg.Follow, UpdatedAt: cfg.UpdatedAt,
		Pilots:   append([]uuid.UUID{}, cfg.Pilots...),
		Excluded: make([]rolloutExcludedResponse, 0, len(cfg.Excluded)),
		State:    plan.State, Reason: reasonOrNil(plan.Reason),
		Total: plan.Total, OnTarget: plan.OnTarget, Soaked: plan.Soaked, Open: plan.Open, Limit: plan.Limit,
		Machines: make([]rolloutMachineResponse, 0, len(plan.Machines)),
	}
	if cfg.TargetManifestSHA != "" {
		out.Target = &rolloutTargetResponse{
			ManifestSHA256: cfg.TargetManifestSHA, Version: cfg.TargetVersion, Serial: cfg.TargetSerial, Since: cfg.TargetSince,
		}
	}
	for id, reason := range cfg.Excluded {
		out.Excluded = append(out.Excluded, rolloutExcludedResponse{ServerID: id, Reason: reason})
	}
	sort.Slice(out.Excluded, func(a, b int) bool { return out.Excluded[a].ServerID.String() < out.Excluded[b].ServerID.String() })
	for _, m := range plan.Machines {
		out.Machines = append(out.Machines, rolloutMachineResponse{
			ServerID: m.ServerID, InstanceID: m.InstanceID, ServerName: m.ServerName,
			Decision: m.Decision, Reason: reasonOrNil(m.Reason), Until: m.Until, Revert: m.Revert,
		})
	}
	return out
}

// writeRollout 读现状并写响应（GET，以及 PATCH 改完之后）。
func (h *Handler) writeRollout(c *gin.Context) {
	view, err := h.svc.RolloutStatus(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rolloutFrom(view))
}

func (h *Handler) getRollout(c *gin.Context) { h.writeRollout(c) }

// rolloutPatchRequest 里没给的字段不动。
type rolloutPatchRequest struct {
	Mode   *string `json:"mode"`
	Follow *bool   `json:"follow"`
	// Target 是 current（把面板现在托管的包定为目标）或 none（清空目标）
	Target *string `json:"target"`
	// Pilots 整份替换试点服务器名单，空数组即清空
	Pilots *[]string `json:"pilots"`
}

func (h *Handler) patchRollout(c *gin.Context) {
	var req rolloutPatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	patch := service.RolloutPatch{Mode: req.Mode, Follow: req.Follow, Target: req.Target}
	if req.Pilots != nil {
		pilots := make([]uuid.UUID, 0, len(*req.Pilots))
		for _, raw := range *req.Pilots {
			id, err := uuid.Parse(raw)
			if err != nil {
				httpx.Fail(c, errs.Invalid(map[string]string{"pilots": "服务器 ID 格式不正确"}))
				return
			}
			pilots = append(pilots, id)
		}
		patch.Pilots = &pilots
	}
	if err := h.svc.UpdateRollout(c.Request.Context(), patch); err != nil {
		httpx.Fail(c, err)
		return
	}
	h.writeRollout(c)
}

type rolloutExcludeRequest struct {
	Reason string `json:"reason"`
}

// rolloutServerID 取路径里的服务器 id；格式不对时已写好响应，ok 为假。
func rolloutServerID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"id": "服务器 ID 格式不正确"}))
		return uuid.Nil, false
	}
	return id, true
}

func (h *Handler) excludeRollout(c *gin.Context) {
	id, ok := rolloutServerID(c)
	if !ok {
		return
	}
	var req rolloutExcludeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.ExcludeRollout(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rolloutExcludedResponse{ServerID: id, Reason: req.Reason})
}

func (h *Handler) includeRollout(c *gin.Context) {
	id, ok := rolloutServerID(c)
	if !ok {
		return
	}
	if err := h.svc.IncludeRollout(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
