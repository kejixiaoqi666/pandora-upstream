package handler

import (
	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// clientUARuleDTO 是一条客户端识别规则（GET/POST v1/settings/order-source）。
type clientUARuleDTO struct {
	Name    string `json:"name"`
	Keyword string `json:"keyword"`
}

type orderSourceResponse struct {
	ClientUARules []clientUARuleDTO `json:"client_ua_rules"`
}

// setOrderSourceRequest 整份写入；client_ua_rules 必填（清空传 []）。
type setOrderSourceRequest struct {
	ClientUARules *[]clientUARuleDTO `json:"client_ua_rules"`
}

func orderSourceFrom(v service.OrderSource) orderSourceResponse {
	out := orderSourceResponse{ClientUARules: make([]clientUARuleDTO, 0, len(v.ClientUARules))}
	for _, r := range v.ClientUARules {
		out.ClientUARules = append(out.ClientUARules, clientUARuleDTO{Name: r.Name, Keyword: r.Keyword})
	}
	return out
}

func (h *Handler) getOrderSource(c *gin.Context) {
	v, err := h.svc.OrderSource(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, orderSourceFrom(v))
}

func (h *Handler) setOrderSource(c *gin.Context) {
	ctx := c.Request.Context()
	var req setOrderSourceRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.ClientUARules == nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"client_ua_rules": "必填"}))
		return
	}
	v := service.OrderSource{ClientUARules: make([]service.ClientUARule, 0, len(*req.ClientUARules))}
	for _, r := range *req.ClientUARules {
		v.ClientUARules = append(v.ClientUARules, service.ClientUARule{Name: r.Name, Keyword: r.Keyword})
	}
	if err := h.svc.SetOrderSource(ctx, v); err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := h.svc.OrderSource(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, orderSourceFrom(out))
}
