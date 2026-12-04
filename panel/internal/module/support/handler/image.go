package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/support/service"
)

// writeImage 写工单图片字节（非 JSON 出口，forbidigo 白名单按这个文件放行）。
// Content-Type 只会是 service 核过的 image/jpeg、image/png 或 image/webp；CSP sandbox 与 nosniff 让它即使被当页面直接打开也跑不了脚本。
func writeImage(c *gin.Context, name string, b service.AttachmentBlob) {
	h := c.Writer.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", `inline; filename="`+name+`"`)
	h.Set("Cache-Control", "private, no-store")
	c.Data(http.StatusOK, b.Mime, b.Data)
}
