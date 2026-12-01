package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/gin-gonic/gin"
)

// deviceRequest 是用户端上报的设备特征（关联团伙用，第 3 批 d）。
type deviceRequest struct {
	Platform string `json:"platform" binding:"max=64"`
	Screen   string `json:"screen" binding:"max=32"`
	Cores    int    `json:"cores"`
	Timezone string `json:"timezone" binding:"max=64"`
}

// SwitchDeviceProbe 是设备特征上报的功能开关（与 settings 的 SwitchSecurityDeviceProbe 同值）：新装时迁移种为关闭（00207，升级时已有上报数据的种为开启），
// 管理员在后台打开之前这条接口回 503、不落库；后台的同设备团伙报告只读已有的数据，不受它管。
const SwitchDeviceProbe = "security.device_probe"

// reportDevice 处理 POST /v1/me/device：记一次本人的设备特征，204。
func (h *Handler) reportDevice(c *gin.Context) {
	var req deviceRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.ReportDevice(c.Request.Context(), service.DeviceReport(req)); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// deviceLimit 是设备上报的限流：按账号每小时 10 次（用户端每次打开只报一次）；Redis 故障放行，上报只是线索。
func (h *Handler) deviceLimit() gin.HandlerFunc {
	if h.limiter == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.limiter.Middleware(ratelimit.Dimension{
		Rule: ratelimit.PerWindow("me_device", 10, time.Hour),
		Key: func(c *gin.Context) (string, bool) {
			p, ok := authn.FromGin(c)
			if !ok {
				return "", false
			}
			return p.UserID.String(), true
		},
	})
}

// ringsResponse 是关联团伙（风控页「关联团伙」视图）。
type ringsResponse struct {
	Since         time.Time      `json:"since"`
	Total         int            `json:"total"`
	Accounts      int            `json:"accounts"`
	SharedSkipped int            `json:"shared_skipped"`
	Capped        bool           `json:"capped"`
	Rings         []ringResponse `json:"rings"`
}

type ringResponse struct {
	Size     int                  `json:"size"`
	LastSeen time.Time            `json:"last_seen"`
	Members  []ringMemberResponse `json:"members"`
	Links    []ringLinkResponse   `json:"links"`
}

type ringMemberResponse struct {
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	Status       string    `json:"status"`
	RegisteredAt time.Time `json:"registered_at"`
}

type ringLinkResponse struct {
	Kind     string `json:"kind"`
	IP       string `json:"ip"`
	Device   string `json:"device"`
	Accounts int    `json:"accounts"`
}

func (h *Handler) rings(c *gin.Context) {
	r, err := h.svc.Rings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := ringsResponse{Since: r.Since, Total: r.Total, Accounts: r.Accounts, SharedSkipped: r.SharedSkipped, Capped: r.Capped, Rings: make([]ringResponse, 0, len(r.Items))}
	for _, ring := range r.Items {
		rr := ringResponse{Size: ring.Size, LastSeen: ring.LastSeen, Members: make([]ringMemberResponse, 0, len(ring.Members)), Links: make([]ringLinkResponse, 0, len(ring.Links))}
		for _, m := range ring.Members {
			rr.Members = append(rr.Members, ringMemberResponse{UserID: m.UserID.String(), Email: m.Email, Status: m.Status, RegisteredAt: m.RegisteredAt})
		}
		for _, l := range ring.Links {
			rr.Links = append(rr.Links, ringLinkResponse(l))
		}
		out.Rings = append(out.Rings, rr)
	}
	httpx.OK(c, out)
}
