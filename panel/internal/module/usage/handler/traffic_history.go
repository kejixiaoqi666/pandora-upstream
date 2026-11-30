package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// trafficDayResponse 是按日的一天：day 是北京时间日期。
type trafficDayResponse struct {
	Day      string `json:"day"`
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
	Billed   int64  `json:"billed"`
}

// trafficHourResponse 是按小时的一小时：at 是该小时整点（UTC，RFC 3339）。
type trafficHourResponse struct {
	At       time.Time `json:"at"`
	Upload   int64     `json:"upload"`
	Download int64     `json:"download"`
	Billed   int64     `json:"billed"`
}

type subscriptionTrafficResponse struct {
	Daily  []trafficDayResponse  `json:"daily"`
	Hourly []trafficHourResponse `json:"hourly"`
}

func subscriptionTrafficResponseFrom(t service.TrafficHistory) subscriptionTrafficResponse {
	out := subscriptionTrafficResponse{
		Daily:  make([]trafficDayResponse, 0, len(t.Daily)),
		Hourly: make([]trafficHourResponse, 0, len(t.Hourly)),
	}
	for _, p := range t.Daily {
		out.Daily = append(out.Daily, trafficDayResponse{Day: p.At.Format(time.DateOnly), Upload: p.Upload, Download: p.Download, Billed: p.Billed})
	}
	for _, p := range t.Hourly {
		out.Hourly = append(out.Hourly, trafficHourResponse{At: p.At.UTC(), Upload: p.Upload, Download: p.Download, Billed: p.Billed})
	}
	return out
}

func (h *Handler) subscriptionTraffic(c *gin.Context) {
	// 路径里的 id 不是 UUID 回 404（与 node 时期同口径）
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	t, err := h.svc.SubscriptionTraffic(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, subscriptionTrafficResponseFrom(t))
}
