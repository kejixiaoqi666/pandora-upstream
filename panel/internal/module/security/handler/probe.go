package handler

import (
	"context"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// ProbeService 是探测路径统计用到的 guard service 方法。
type ProbeService interface {
	ProbeReportOf(ctx context.Context, days int) (service.ProbeReport, error)
}

type probePathDTO struct {
	Path    string          `json:"path"`
	Hits    int64           `json:"hits"`
	Sources int             `json:"sources"`
	Classes []probeClassDTO `json:"classes"`
	LastAt  time.Time       `json:"last_at"`
}

type probeReportDTO struct {
	Days    int             `json:"days"`
	Hits    int64           `json:"hits"`
	Classes []probeClassDTO `json:"classes"`
	Paths   []probePathDTO  `json:"paths"`
}

// probes 是 GET /v1/guard/probes?days=：近几天没匹配任何路由的请求，按净化后的路径合计。
func (h *Handler) probes(c *gin.Context) {
	days := 7
	if raw := c.Query("days"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "格式不正确"}))
			return
		}
		days = v
	}
	r, err := h.svc.ProbeReportOf(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := probeReportDTO{Days: r.Days, Hits: r.Hits, Classes: probeClasses(r.Classes), Paths: make([]probePathDTO, 0, len(r.Rows))}
	for _, x := range r.Rows {
		out.Paths = append(out.Paths, probePathDTO{Path: x.Path, Hits: x.Hits, Sources: x.Sources, Classes: probeClasses(x.Classes), LastAt: x.LastAt})
	}
	httpx.OK(c, out)
}

func probeClasses(in []service.Count) []probeClassDTO {
	out := make([]probeClassDTO, 0, len(in))
	for _, x := range in {
		out = append(out, probeClassDTO{Name: x.Name, N: x.N})
	}
	return out
}

type probeClassDTO struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}
