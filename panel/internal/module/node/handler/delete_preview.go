package handler

// 删节点、删服务器前的预检（只读）：弹窗据此只显示真有的风险；金额是整数分。

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

type nodeDeletePoolResponse struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Plans []string  `json:"plans"`
}

type nodeDeleteChainResponse struct {
	GroupID uuid.UUID `json:"group_id"`
	Name    string    `json:"name"`
	// Role 是 entry（节点是入口，整组断）或 landing（节点是某个成员的落地，这一条断）
	Role string `json:"role"`
}

// nodeDeletePreviewResponse 是 GET /v1/nodes/:id/delete-preview。删除时把 refund_total 原样放进请求的 expected_refund。
type nodeDeletePreviewResponse struct {
	ID            uuid.UUID                 `json:"id"`
	Name          string                    `json:"name"`
	ServingStatus string                    `json:"serving_status"`
	RowVersion    int64                     `json:"row_version"`
	OnlineUsers   int                       `json:"online_users"`
	EmptiedPools  []nodeDeletePoolResponse  `json:"emptied_pools"`
	BrokenChains  []nodeDeleteChainResponse `json:"broken_chains"`
	// ArchivedProducts 是会下架的在售节点商品名
	ArchivedProducts []string `json:"archived_products"`
	RefundUsers      int      `json:"refund_users"`
	RefundTotal      int64    `json:"refund_total"`
	VoidOnlyUsers    int      `json:"void_only_users"`
}

func (h *Handler) nodeDeletePreview(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := h.svc.PreviewNodeDelete(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := nodeDeletePreviewResponse{
		ID: p.ID, Name: p.Name, ServingStatus: p.ServingStatus, RowVersion: p.RowVersion, OnlineUsers: p.OnlineUsers,
		EmptiedPools: make([]nodeDeletePoolResponse, 0, len(p.EmptiedPools)), BrokenChains: make([]nodeDeleteChainResponse, 0, len(p.BrokenChains)),
		ArchivedProducts: p.ActiveProducts, RefundUsers: p.RefundUsers, RefundTotal: money.MustCents(p.RefundTotal), VoidOnlyUsers: p.VoidOnlyUsers,
	}
	for _, x := range p.EmptiedPools {
		out.EmptiedPools = append(out.EmptiedPools, nodeDeletePoolResponse{ID: x.ID, Name: x.Name, Plans: x.Plans})
	}
	for _, x := range p.BrokenChains {
		out.BrokenChains = append(out.BrokenChains, nodeDeleteChainResponse{GroupID: x.GroupID, Name: x.Name, Role: x.Role})
	}
	httpx.OK(c, out)
}

type serverDeleteNodeResponse struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Protocol string    `json:"protocol"`
	// Action 是 retire（在役的，会下线）或 unbind（草稿、已停用的，只解绑、留作配置）
	Action string `json:"action"`
	// Sold 为真：这个节点还在单独卖或有人付费买着，服务器删不了，先到节点页逐个删
	Sold bool `json:"sold"`
}

// serverDeletePreviewResponse 是 GET /v1/servers/:id/delete-preview。online_users 是这些节点在线人数按节点相加。
type serverDeletePreviewResponse struct {
	ID          uuid.UUID                  `json:"id"`
	Name        string                     `json:"name"`
	Status      string                     `json:"status"`
	RowVersion  int64                      `json:"row_version"`
	Nodes       []serverDeleteNodeResponse `json:"nodes"`
	OnlineUsers int                        `json:"online_users"`
}

func (h *Handler) serverDeletePreview(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := h.svc.PreviewServerDelete(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := serverDeletePreviewResponse{ID: p.ID, Name: p.Name, Status: p.Status, RowVersion: p.RowVersion, OnlineUsers: p.OnlineUsers,
		Nodes: make([]serverDeleteNodeResponse, 0, len(p.Nodes))}
	for _, n := range p.Nodes {
		out.Nodes = append(out.Nodes, serverDeleteNodeResponse(n))
	}
	httpx.OK(c, out)
}
