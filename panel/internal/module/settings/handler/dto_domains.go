package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 域名分工：官网域名（site.url）与订阅域名各有自己的接口，这里只管通信域名（节点连面板的域名）
// 与节点通道的传输优先序（同一张「通信」页）。

type nodeDomainResponse struct {
	// URL 是当前生效的通信域名（不带末尾 /）；Stored 是后台存的，空表示在用安装时的地址 Fallback。
	URL      string `json:"url"`
	Stored   string `json:"stored"`
	Fallback string `json:"fallback"`
}

type domainsResponse struct {
	Node nodeDomainResponse `json:"node"`
	// TransportOrder 是节点通道的传输优先序（grpc / websocket / https 的一个排列），节点下次建流时生效
	TransportOrder []string `json:"transport_order"`
}

type setDomainsRequest struct {
	// NodeURL 是通信域名；空串 = 恢复用安装时的地址
	NodeURL *string `json:"node_url"`
	// TransportOrder 给了就整组替换
	TransportOrder *[]string `json:"transport_order"`
}

func (h *Handler) domainsView(c *gin.Context) (domainsResponse, error) {
	ctx := c.Request.Context()
	order, err := h.svc.NodeTransportOrder(ctx)
	if err != nil {
		return domainsResponse{}, err
	}
	return domainsResponse{Node: nodeDomainResponse{
		URL: h.svc.NodeURL(ctx), Stored: h.svc.NodeURLStored(ctx), Fallback: h.svc.SiteURLFallback(),
	}, TransportOrder: order}, nil
}

func (h *Handler) getDomains(c *gin.Context) {
	v, err := h.domainsView(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, v)
}

func (h *Handler) setDomains(c *gin.Context) {
	var req setDomainsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.NodeURL != nil {
		if err := h.svc.SetNodeURL(c.Request.Context(), *req.NodeURL); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if req.TransportOrder != nil {
		if err := h.svc.SetNodeTransportOrder(c.Request.Context(), *req.TransportOrder); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	v, err := h.domainsView(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, v)
}
