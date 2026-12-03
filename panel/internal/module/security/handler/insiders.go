package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// InsiderService 是内鬼名单用到的 service 方法。
type InsiderService interface {
	ListInsiders(ctx context.Context, f service.InsiderFilter) ([]service.Insider, int64, service.InsiderCounts, error)
	AddInsiders(ctx context.Context, in service.AddInsidersInput) (service.AddInsidersResult, error)
}

// 内鬼名单只增不删：没有删除与修改接口。读与加都只要登录。
func (h *Handler) registerInsiders(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/guard/insiders", k.RequireAuth, h.listInsiders)
	v1.POST("/guard/insiders", k.RequireAuth, k.Idempotency("guard_insider_add"), h.addInsiders)
}

type insiderDTO struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Value     string    `json:"value"`
	Label     string    `json:"label"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

type insidersResponse struct {
	Insiders []insiderDTO `json:"insiders"`
	Total    int64        `json:"total"`
	Emails   int64        `json:"emails"`
	IPs      int64        `json:"ips"`
}

func (h *Handler) listInsiders(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, counts, err := h.svc.ListInsiders(c.Request.Context(), service.InsiderFilter{Kind: c.Query("kind"), Q: c.Query("q"), Limit: limit, Offset: offset})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := insidersResponse{Insiders: make([]insiderDTO, 0, len(rows)), Total: total, Emails: counts.Emails, IPs: counts.IPs}
	for _, r := range rows {
		out.Insiders = append(out.Insiders, insiderDTO(r))
	}
	httpx.OK(c, out)
}

type insiderEntryRequest struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
	Label string `json:"label"`
}

type addInsidersRequest struct {
	Entries []insiderEntryRequest `json:"entries"`
	Note    string                `json:"note"`
	Reason  string                `json:"reason"`
}

func (h *Handler) addInsiders(c *gin.Context) {
	var req addInsidersRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	entries := make([]service.InsiderEntry, 0, len(req.Entries))
	for _, e := range req.Entries {
		entries = append(entries, service.InsiderEntry(e))
	}
	res, err := h.svc.AddInsiders(c.Request.Context(), service.AddInsidersInput{Entries: entries, Note: req.Note, Reason: req.Reason})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if res.Invalid == nil {
		res.Invalid = []string{}
	}
	httpx.Created(c, addRulesResponse(res))
}
