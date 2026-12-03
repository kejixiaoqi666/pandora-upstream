package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// adjustRequest 是 POST /subscriptions/:id/adjust（后台「调整」表单）：每一项是可省的对象，省略 = 不改这一项；
// 对象里的 null 是这一项的取值（限速、设备数 null 跟随套餐）。
type adjustRequest struct {
	PlanID    *string                 `json:"plan_id"`
	Traffic   *trafficOverrideRequest `json:"traffic"`
	UsedBytes *int64                  `json:"used_bytes"`
	PeriodEnd *time.Time              `json:"period_end"`
	Speed     *speedOverrideRequest   `json:"speed"`
	Devices   *adjustDevices          `json:"devices"`
	AdminNote *string                 `json:"admin_note"`
}

// trafficOverrideRequest 是「调整」表单的每期流量：mode 为 plan（跟随套餐，即清除）/ limit / unlimited，
// limit_bytes 只在 limit 时给（0–10 TiB）；一次性套餐只收 limit / unlimited，落在总量上。
type trafficOverrideRequest struct {
	Mode       string `json:"mode"`
	LimitBytes *int64 `json:"limit_bytes"`
}

// speedOverrideRequest 是「调整」表单的限速：throttle_kbps 为 null 跟随套餐（即清除），0 不限速。
type speedOverrideRequest struct {
	ThrottleKbps *int `json:"throttle_kbps"`
}

// adjustDevices 是「调整」表单的设备数：limit null 跟随套餐，0 不限。
type adjustDevices struct {
	Limit *int `json:"limit"`
}

// adjustResponse 是调整结果：applied 是这次提交处理过的项（表单键；同值的项照样列出，但单项入口不写审计）。
type adjustResponse struct {
	Applied []string `json:"applied"`
}

// adminAdjust 一次提交「调整」表单的多项（一个事务、逐项审计；校验在 service）。
func (h *Handler) adminAdjust(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req adjustRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in := service.AdminAdjustment{UsedBytes: req.UsedBytes, PeriodEnd: req.PeriodEnd, AdminNote: req.AdminNote}
	if req.PlanID != nil {
		pid, err := uuid.Parse(*req.PlanID)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{service.AdjustPlan: "套餐不存在"}))
			return
		}
		in.PlanID = &pid
	}
	if req.Traffic != nil {
		in.Traffic = &service.TrafficAdjust{Mode: req.Traffic.Mode, Limit: req.Traffic.LimitBytes}
	}
	if req.Speed != nil {
		in.Speed = &service.SpeedAdjust{Kbps: req.Speed.ThrottleKbps}
	}
	if req.Devices != nil {
		in.Devices = &service.DevicesAdjust{Limit: req.Devices.Limit}
	}
	applied, err := h.svc.AdminAdjust(c.Request.Context(), id, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if applied == nil {
		applied = []string{}
	}
	httpx.OK(c, adjustResponse{Applied: applied})
}
