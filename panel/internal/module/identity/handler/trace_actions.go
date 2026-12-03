package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// traceActionsResponse 是溯源总览「操作」排行的响应。
type traceActionsResponse struct {
	Window            string                  `json:"window"`
	Since             time.Time               `json:"since"`
	Groups            []traceActionGroupDTO   `json:"groups"`
	IPs               []traceActionIPResponse `json:"ips"`
	UnmatchedPayments int                     `json:"unmatched_payments"`
}

// traceActionGroupDTO 是一个操作类型的合计：group 是类型代号（login、login_failed、registered、link、password、order、payment）。
type traceActionGroupDTO struct {
	Group    string `json:"group"`
	Events   int    `json:"events"`
	IPs      int    `json:"ips"`
	Accounts int    `json:"accounts"`
}

// traceActionIPResponse 是一个来源 IP 的行；IP 只给打码形式，明文经 token 调 /trace/reveal 取。
type traceActionIPResponse struct {
	Token       string         `json:"token"`
	IPMasked    string         `json:"ip_masked"`
	Geo         string         `json:"geo"`
	NetworkKind string         `json:"network_kind"`
	Counts      map[string]int `json:"counts"`
	Total       int            `json:"total"`
	Accounts    int            `json:"accounts"`
	Last        time.Time      `json:"last"`
}

func (h *Handler) traceActions(c *gin.Context) {
	var q traceQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.TraceActions(c.Request.Context(), q.Window)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := traceActionsResponse{Window: r.Window, Since: r.Since, UnmatchedPayments: r.UnmatchedPayments,
		Groups: make([]traceActionGroupDTO, 0, len(r.Groups)), IPs: make([]traceActionIPResponse, 0, len(r.IPs))}
	for _, g := range r.Groups {
		out.Groups = append(out.Groups, traceActionGroupDTO{Group: g.Group, Events: g.Events, IPs: g.IPs, Accounts: g.Accounts})
	}
	for _, ip := range r.IPs {
		out.IPs = append(out.IPs, traceActionIPResponse{Token: ip.Token, IPMasked: ip.IPMasked, Geo: ip.Geo, NetworkKind: ip.NetworkKind,
			Counts: ip.Counts, Total: ip.Total, Accounts: ip.Accounts, Last: ip.Last})
	}
	httpx.OK(c, out)
}
