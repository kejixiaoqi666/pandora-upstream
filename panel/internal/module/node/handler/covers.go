package handler

// 订阅伪装域名的后台接口：入口地址（IPv4 或 IPv6）→ 订阅里替它出面的域名。

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type coverHostResponse struct {
	Address   string    `json:"address"`
	CoverHost string    `json:"cover_host"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type coverHostPutRequest struct {
	CoverHost string `json:"cover_host"`
}

func coverHostFrom(c service.CoverHost) coverHostResponse {
	return coverHostResponse{Address: c.Address, CoverHost: c.CoverHost, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

func (h *Handler) listCoverHosts(c *gin.Context) {
	list, err := h.svc.ListCoverHosts(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]coverHostResponse, len(list))
	for i, it := range list {
		out[i] = coverHostFrom(it)
	}
	httpx.OK(c, out)
}

func (h *Handler) putCoverHost(c *gin.Context) {
	var req coverHostPutRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	got, err := h.svc.PutCoverHost(c.Request.Context(), c.Param("address"), req.CoverHost)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, coverHostFrom(got))
}

func (h *Handler) deleteCoverHost(c *gin.Context) {
	if err := h.svc.DeleteCoverHost(c.Request.Context(), c.Param("address")); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeDeletedResponse{Deleted: true})
}
