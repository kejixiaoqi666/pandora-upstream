package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// traceClientsResponse 是溯源总览「客户端」排行的响应。
type traceClientsResponse struct {
	Window   string                `json:"window"`
	Since    time.Time             `json:"since"`
	Families []traceClientResponse `json:"families"`
	Results  []traceClientResponse `json:"results"`
	Kinds    []traceClientResponse `json:"kinds"`
}

// traceClientResponse 是一行：key 是客户端家族代号或拉取结果代号。
type traceClientResponse struct {
	Key      string `json:"key"`
	Fetches  int    `json:"fetches"`
	Failures int    `json:"failures"`
	IPs      int    `json:"ips"`
	Accounts int    `json:"accounts"`
}

func (h *Handler) traceClients(c *gin.Context) {
	var q traceQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.TraceClients(c.Request.Context(), q.Window)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, traceClientsResponse{Window: r.Window, Since: r.Since, Families: traceClientRows(r.Families), Results: traceClientRows(r.Results), Kinds: traceClientRows(r.Kinds)})
}

func traceClientRows(in []service.TraceFetchClient) []traceClientResponse {
	out := make([]traceClientResponse, 0, len(in))
	for _, r := range in {
		out = append(out, traceClientResponse(r))
	}
	return out
}
