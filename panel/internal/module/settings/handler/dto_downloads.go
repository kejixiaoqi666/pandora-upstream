package handler

import (
	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

type downloadAppItem struct {
	Platform string `json:"platform"`
	Name     string `json:"name"`
	URL      string `json:"url"`
}

// downloadsResponse 是客户端下载设置（后台）与用户端的公开列表共用的形状；apps 永远是数组（没有时是 []）。
type downloadsResponse struct {
	Apps []downloadAppItem `json:"apps"`
}

// setDownloadsRequest 整份替换：apps 必须给（空数组 = 清空），缺了回 422，免得一次漏字段把已填的清掉。
type setDownloadsRequest struct {
	Apps *[]downloadAppItem `json:"apps"`
}

func downloadsToResponse(v service.Downloads) downloadsResponse {
	apps := make([]downloadAppItem, len(v.Apps))
	for i, a := range v.Apps {
		apps[i] = downloadAppItem{Platform: a.Platform, Name: a.Name, URL: a.URL}
	}
	return downloadsResponse{Apps: apps}
}

func (h *Handler) getDownloads(c *gin.Context) {
	v, err := h.svc.Downloads(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, downloadsToResponse(v))
}

func (h *Handler) setDownloads(c *gin.Context) {
	ctx := c.Request.Context()
	var req setDownloadsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.Apps == nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"apps": "请提交完整的下载地址列表（没有就给空列表）"}))
		return
	}
	apps := make([]service.DownloadApp, len(*req.Apps))
	for i, a := range *req.Apps {
		apps[i] = service.DownloadApp{Platform: a.Platform, Name: a.Name, URL: a.URL}
	}
	if err := h.svc.SetDownloads(ctx, apps); err != nil {
		httpx.Fail(c, err)
		return
	}
	// 回写入后的值（去过首尾空白），后台据此刷新
	v, err := h.svc.Downloads(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, downloadsToResponse(v))
}

// clientDownloads 是用户端公开的下载地址列表：登录前后都能看，只含可以公开的三个字段，库里不合规的行已被丢掉。
func (h *Handler) clientDownloads(c *gin.Context) {
	v, err := h.svc.PublicDownloads(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, downloadsToResponse(v))
}
