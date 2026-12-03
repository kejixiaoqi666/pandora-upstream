package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// overseasQuery 是境外注册观察的查询参数；window 取值在 service 校验。
type overseasQuery struct {
	Window string `form:"window" binding:"max=10"`
}

// overseasResponse 是境外注册观察（风控页的「境外注册」视图）。
type overseasResponse struct {
	Window        string                    `json:"window"`
	Since         time.Time                 `json:"since"`
	Registered    int                       `json:"registered"`
	Capped        bool                      `json:"capped"`
	Overseas      int                       `json:"overseas"`
	SharedSkipped int                       `json:"shared_skipped"`
	Unknown       int                       `json:"unknown"`
	Converted     int                       `json:"converted"`
	Countries     []overseasCountryResponse `json:"countries"`
	Items         []overseasItemResponse    `json:"items"`
	ItemsCapped   bool                      `json:"items_capped"`
}

type overseasCountryResponse struct {
	Country   string `json:"country"`
	Accounts  int    `json:"accounts"`
	Converted int    `json:"converted"`
}

type overseasItemResponse struct {
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	Status       string    `json:"status"`
	RegisteredAt time.Time `json:"registered_at"`
	IP           string    `json:"ip"`
	Geo          string    `json:"geo"`
	NetworkKind  string    `json:"network_kind"`
	SameIP       int       `json:"same_ip"`
	TrafficUsed  *int64    `json:"traffic_used"`
	Converted    bool      `json:"converted"`
}

func (h *Handler) overseasSignups(c *gin.Context) {
	var q overseasQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.OverseasSignups(c.Request.Context(), q.Window)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toOverseasResponse(r))
}

func toOverseasResponse(r service.OverseasReport) overseasResponse {
	out := overseasResponse{
		Window: r.Window, Since: r.Since, Registered: r.Registered, Capped: r.Capped, Overseas: r.Overseas,
		SharedSkipped: r.SharedSkipped, Unknown: r.Unknown, Converted: r.Converted, ItemsCapped: r.ItemsCapped,
		Countries: make([]overseasCountryResponse, 0, len(r.Countries)),
		Items:     make([]overseasItemResponse, 0, len(r.Items)),
	}
	for _, c := range r.Countries {
		out.Countries = append(out.Countries, overseasCountryResponse(c))
	}
	for _, it := range r.Items {
		out.Items = append(out.Items, overseasItemResponse{
			UserID: it.UserID.String(), Email: it.Email, Status: it.Status, RegisteredAt: it.RegisteredAt, IP: it.IP,
			Geo: it.Geo, NetworkKind: it.Kind, SameIP: it.SameIP, TrafficUsed: it.TrafficUsed, Converted: it.Converted,
		})
	}
	return out
}
