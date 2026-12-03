package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/content/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
)

type listAdminPagesResponse struct {
	Pages []adminPageView `json:"pages"`
}

type getAdminPageResponse struct {
	Page adminPageView `json:"page"`
}

type publishPageResponse struct {
	Page publishPageSaved `json:"page"`
}

type publishPageSaved struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	Version int    `json:"version"`
	Status  string `json:"status"`
}

type archivePageResponse struct {
	Page archivePageResult `json:"page"`
}

type archivePageResult struct {
	ID              string `json:"id"`
	Version         int    `json:"version"`
	Status          string `json:"status"`
	AlreadyArchived bool   `json:"already_archived"`
}

// listAdminPages 后台内容页列表。
func (h *Handler) listAdminPages(c *gin.Context) {
	limit, _, err := pagination.Parse(c, 200, 500)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, err := h.svc.ListAdmin(c.Request.Context(), service.ListFilter{
		Kind:   c.Query("kind"),
		Status: c.Query("status"),
		Query:  c.Query("q"),
		Limit:  limit,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]adminPageView, 0, len(rows))
	for _, row := range rows {
		out = append(out, adminPageFrom(row))
	}
	httpx.OK(c, listAdminPagesResponse{Pages: out})
}

// getAdminPage 后台单版本详情（含正文）。
func (h *Handler) getAdminPage(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	page, err := h.svc.GetAdmin(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, getAdminPageResponse{Page: adminPageFrom(page)})
}

// publishPage 发一个新版本。
func (h *Handler) publishPage(c *gin.Context) {
	var req publishRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.PublishVersion(c.Request.Context(), req.publishInput())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, publishPageResponse{
		Page: publishPageSaved{
			ID:      res.ID.String(),
			Slug:    res.Slug,
			Version: res.Version,
			Status:  res.Status,
		},
	})
}

// archivePage 归档指定版本。
func (h *Handler) archivePage(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req archiveRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.Archive(c.Request.Context(), id, req.ExpectedVersion)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, archivePageResponse{
		Page: archivePageResult{
			ID:              res.ID.String(),
			Version:         res.Version,
			Status:          res.Status,
			AlreadyArchived: res.AlreadyArchived,
		},
	})
}

// pageDeletePreviewResponse 是删一篇内容前的预检（id 是任一版本的 id，同 slug 的全部版本一起删）：mode 恒为 purge；
// versions 是共几个版本，published 是其中已发布的个数（用户端帮助中心可能正在看）。内容删除不会被拦，所以没有 blocked / reason / fix。
type pageDeletePreviewResponse struct {
	Mode      string `json:"mode"`
	Slug      string `json:"slug"`
	Title     string `json:"title"`
	Versions  int    `json:"versions"`
	Published int    `json:"published"`
}

// pageDeletedResponse 是删除一篇内容的回包：mode 恒为 purge，versions 是删掉的版本数。
type pageDeletedResponse struct {
	Deleted  bool   `json:"deleted"`
	Mode     string `json:"mode"`
	Slug     string `json:"slug"`
	Versions int    `json:"versions"`
}

// deletePage 物理删除一篇内容的全部版本。
func (h *Handler) deletePage(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	p, err := h.svc.Delete(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, pageDeletedResponse{Deleted: true, Mode: "purge", Slug: p.Slug, Versions: p.Versions})
}

// pageDeletePreview 对应 GET /v1/content-pages/:id/delete-preview：只读。
func (h *Handler) pageDeletePreview(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	p, err := h.svc.PreviewDelete(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, pageDeletePreviewResponse{Mode: "purge", Slug: p.Slug, Title: p.Title, Versions: p.Versions, Published: p.Published})
}
