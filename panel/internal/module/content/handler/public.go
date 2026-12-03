package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/content/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type listCustomerPagesResponse struct {
	Pages []customerPageView `json:"pages"`
}

type getCustomerPageResponse struct {
	Page customerPageView `json:"page"`
}

func visibleFilter(c *gin.Context, withQuery bool) service.VisibleFilter {
	f := service.VisibleFilter{
		Kind: c.Query("kind"),
	}
	if withQuery {
		f.Query = c.Query("q")
	}
	return f
}

// listCustomerPages 用户端可见文章列表。
func (h *Handler) listCustomerPages(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, ok := authn.FromGin(c)
	if !ok {
		httpx.Fail(c, errs.New(errs.Unauthorized))
		return
	}
	rows, err := h.svc.ListVisible(c.Request.Context(), p.UserID, visibleFilter(c, true))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]customerPageView, 0, len(rows))
	for _, row := range rows {
		out = append(out, customerPageFrom(row))
	}
	httpx.OK(c, listCustomerPagesResponse{Pages: out})
}

// getCustomerPage 用户端单篇文章（含正文）。
func (h *Handler) getCustomerPage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, ok := authn.FromGin(c)
	if !ok {
		httpx.Fail(c, errs.New(errs.Unauthorized))
		return
	}
	slug := c.Param("slug")
	page, err := h.svc.GetVisible(c.Request.Context(), p.UserID, slug, visibleFilter(c, false))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, getCustomerPageResponse{Page: customerPageFrom(page)})
}
