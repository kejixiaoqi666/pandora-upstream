package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type accountsResponse struct {
	Created   int `json:"created"`
	Remaining int `json:"remaining"`
}

// ensureAccounts 给自己名下还没挂靠账号的分销订阅补建账号（一次最多一批，可重复点）。
func (h *Handler) ensureAccounts(c *gin.Context) {
	r, err := h.svc.EnsureAccounts(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, accountsResponse{Created: r.Created, Remaining: r.Remaining})
}

type statsTotalsDTO struct {
	Opened   int   `json:"opened"`
	Renewed  int   `json:"renewed"`
	Spent    int64 `json:"spent"`
	Refunded int64 `json:"refunded"`
	// Destroyed 是销毁的份数
	Destroyed int `json:"destroyed"`
}

type statsDayDTO struct {
	Date string `json:"date"`
	statsTotalsDTO
}

type statsResponse struct {
	Today statsTotalsDTO `json:"today"`
	Week  statsTotalsDTO `json:"week"`
	Month statsTotalsDTO `json:"month"`
	All   statsTotalsDTO `json:"all"`
	Days  []statsDayDTO  `json:"days"`
}

func (cc *cents) totals(t service.StatsTotals) statsTotalsDTO {
	return statsTotalsDTO{Opened: t.Opened, Renewed: t.Renewed, Spent: cc.of(t.Spent), Refunded: cc.of(t.Refunded), Destroyed: t.Destroyed}
}

// stats 是分销中心统计（金额单位：分）。
func (h *Handler) stats(c *gin.Context) {
	st, err := h.svc.MyStats(c.Request.Context())
	writeStats(c, st, err)
}

// adminResellerStats 是后台看某个分销商的统计，形状同分销中心的。
func (h *Handler) adminResellerStats(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	st, err := h.svc.AdminResellerStats(c.Request.Context(), id)
	writeStats(c, st, err)
}

func writeStats(c *gin.Context, st service.Stats, err error) {
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := statsResponse{
		Today: cc.totals(st.Today), Week: cc.totals(st.Week), Month: cc.totals(st.Month), All: cc.totals(st.All),
		Days: make([]statsDayDTO, 0, len(st.Days)),
	}
	for _, d := range st.Days {
		out.Days = append(out.Days, statsDayDTO{Date: d.Date, statsTotalsDTO: cc.totals(d.StatsTotals)})
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, out)
}

type resellerSalesDTO struct {
	All   salesTotalsDTO `json:"all"`
	Month salesTotalsDTO `json:"month"`
}

// salesTotalsDTO 的 spent 是他付给平台的，refunded 是销毁退给他的；实收 = spent − refunded，由页面算
type salesTotalsDTO struct {
	Opened   int   `json:"opened"`
	Renewed  int   `json:"renewed"`
	Spent    int64 `json:"spent"`
	Refunded int64 `json:"refunded"`
}

func (cc *cents) sales(t service.SalesTotals) salesTotalsDTO {
	return salesTotalsDTO{Opened: t.Opened, Renewed: t.Renewed, Spent: cc.of(t.Spent), Refunded: cc.of(t.Refunded)}
}
