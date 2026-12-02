package handler

import (
	"encoding/json"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// bulkMailRequest 是群发邮件的请求体：filter 与用户列表的 filter 参数、批量预览是同一个 JSON（形状见 identity 的 ParseUserFilter）。
type bulkMailRequest struct {
	Filter  json.RawMessage `json:"filter"`
	Subject string          `json:"subject" binding:"max=1000"`
	Body    string          `json:"body" binding:"max=100000"`
}

type bulkMailResponse struct {
	Queued  int `json:"queued"`
	Skipped int `json:"skipped"`
}

// toInput 解析筛选条件；格式不对回 422。其余取值由 service 校验。
func (r bulkMailRequest) toInput() (service.BulkMailInput, error) {
	f, err := identitysvc.ParseUserFilter(r.Filter)
	if err != nil {
		return service.BulkMailInput{}, err
	}
	return service.BulkMailInput{Filter: f, Subject: r.Subject, Body: r.Body}, nil
}

// sendBulkMail 按筛选给命中用户排群发邮件；返回排了多少封、跳过多少人（发送是异步的）。
func (h *Handler) sendBulkMail(c *gin.Context) {
	var req bulkMailRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in, err := req.toInput()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.SendBulkMail(c.Request.Context(), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, bulkMailResponse{Queued: res.Queued, Skipped: res.Skipped})
}
