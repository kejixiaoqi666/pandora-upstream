package handler

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
)

// nodeAccessQuery 是 GET /v1/users/:id/node-access 的查询参数（form 均为 string）。
type nodeAccessQuery struct {
	From string `form:"from" binding:"max=10"`
	To   string `form:"to" binding:"max=10"`
	Src  string `form:"src" binding:"max=64"`
	Dst  string `form:"dst" binding:"max=255"`
}

type nodeAccessItemResponse struct {
	ServerID    string `json:"server_id"`
	Day         string `json:"day"`
	SrcMasked   string `json:"src_masked"`
	Reveal      string `json:"reveal"`
	Geo         string `json:"geo"`
	NetworkKind string `json:"network_kind"`
	Inbound     string `json:"inbound"`
	Dst         string `json:"dst"`
	Port        int    `json:"port"`
	Network     string `json:"network"`
	Conns       int64  `json:"conns"`
	Fail        int64  `json:"fail"`
	FirstAt     string `json:"first_at"`
	LastAt      string `json:"last_at"`
	// Active 是当天（UTC）有过这条连接的分钟区间 [起, 止]（含两端，UTC 0 点起算的序号 0..1439）；旧行为空数组
	Active [][2]int `json:"active"`
}

type nodeAccessGapResponse struct {
	ServerID string `json:"server_id"`
	Day      string `json:"day"`
	Reason   string `json:"reason"`
	Windows  int64  `json:"windows"`
	Lost     int64  `json:"lost"`
}

type nodeAccessResponse struct {
	From  string                   `json:"from"`
	To    string                   `json:"to"`
	Total int64                    `json:"total"`
	Items []nodeAccessItemResponse `json:"items"`
	Gaps  []nodeAccessGapResponse  `json:"gaps"`
}

// nodeAccess 对应 GET /v1/users/:id/node-access：账号的节点访问日汇总。来源 IP 只给打码串与「显示」令牌。
func (h *Handler) nodeAccess(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	limit, offset, err := pagination.Parse(c, 50, 200)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var q nodeAccessQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		httpx.Fail(c, err)
		return
	}
	from, err := parseQueryDay("from", q.From)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	to, err := parseQueryDay("to", q.To)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.UserNodeAccess(c.Request.Context(), id, service.NodeAccessQuery{
		From: from, To: to, Src: q.Src, Dst: q.Dst, Limit: limit, Offset: offset,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeAccessFrom(page))
}

// parseQueryDay 解析 YYYY-MM-DD；空串返回零值（service 按缺省补）。
func parseQueryDay(field, v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.DateOnly, v)
	if err != nil {
		return time.Time{}, errs.Invalid(map[string]string{field: "日期格式应为 YYYY-MM-DD"})
	}
	return t, nil
}

func nodeAccessFrom(p service.NodeAccessPage) nodeAccessResponse {
	out := nodeAccessResponse{
		From: p.From.Format(time.DateOnly), To: p.To.Format(time.DateOnly), Total: p.Total,
		Items: make([]nodeAccessItemResponse, 0, len(p.Items)), Gaps: make([]nodeAccessGapResponse, 0, len(p.Gaps)),
	}
	for _, it := range p.Items {
		out.Items = append(out.Items, nodeAccessItemResponse{
			ServerID: it.ServerID.String(), Day: it.Day.Format(time.DateOnly), SrcMasked: it.SrcMasked, Reveal: it.Token, Geo: it.Geo,
			NetworkKind: it.NetworkKind, Inbound: it.Inbound, Dst: it.Dst, Port: it.Port, Network: it.Network,
			Conns: it.Conns, Fail: it.Fail, FirstAt: it.FirstAt.Format(time.RFC3339), LastAt: it.LastAt.Format(time.RFC3339), Active: activeOf(it.Spans),
		})
	}
	for _, g := range p.Gaps {
		out.Gaps = append(out.Gaps, nodeAccessGapResponse{
			ServerID: g.ServerID.String(), Day: g.Day.Format(time.DateOnly), Reason: g.Reason, Windows: g.Windows, Lost: g.Lost,
		})
	}
	return out
}

func activeOf(in []service.AccessSpan) [][2]int {
	out := make([][2]int, len(in))
	for i, s := range in {
		out[i] = [2]int{s.From, s.To}
	}
	return out
}
