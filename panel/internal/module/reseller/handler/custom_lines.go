package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type customLinesRequest struct {
	Lines []string `json:"lines"`
}

// setCustomLines 是分销商改自己的自定义线路（他卖出的订阅里的占位节点）；空数组 = 不加。
func (h *Handler) setCustomLines(c *gin.Context) {
	var req customLinesRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetCustomLines(c.Request.Context(), req.Lines); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// linesOrEmpty 让 JSON 里没填的自定义线路是 []，不是 null。
func linesOrEmpty(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}
