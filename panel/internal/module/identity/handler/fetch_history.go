package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
)

// userFetchesQuery 是 GET /v1/users/:id/sub-fetches 的筛选；日期是 UTC 的 YYYY-MM-DD（含两端），空的按最近 30 天。
type userFetchesQuery struct {
	From string `form:"from"`
	To   string `form:"to"`
}

// userFetchItem 是一次订阅拉取。来源 IP 只给打码串与「显示」令牌（明文走 v1/trace/reveal）；
// node_count 只有成功的拉取有，bytes 只有成功与过期提示有，其余为 null。
type userFetchItem struct {
	IPMasked    string    `json:"ip_masked"`
	Reveal      string    `json:"reveal"`
	RequestID   *string   `json:"request_id"`
	UA          string    `json:"ua"`
	Family      string    `json:"family"`
	Result      string    `json:"result"`
	Format      string    `json:"format"`
	At          time.Time `json:"at"`
	Ops         bool      `json:"ops,omitempty"`
	NodeCount   *int      `json:"node_count"`
	Bytes       *int64    `json:"bytes"`
	TokenPrefix string    `json:"token_prefix"`
}

// userFetchesResponse 是用户详情「订阅记录」的一页。
type userFetchesResponse struct {
	Items []userFetchItem `json:"items"`
	Total int64           `json:"total"`
	From  string          `json:"from"`
	To    string          `json:"to"`
}

func (h *Handler) userSubFetches(c *gin.Context) {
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
	var q userFetchesQuery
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
	page, err := h.svc.UserSubFetches(c.Request.Context(), id, service.UserFetchQuery{From: from, To: to, Limit: limit, Offset: offset})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, userFetchesFrom(page))
}

func userFetchesFrom(p service.UserFetchPage) userFetchesResponse {
	out := userFetchesResponse{
		Items: make([]userFetchItem, 0, len(p.Items)), Total: p.Total,
		From: p.From.Format(time.DateOnly), To: p.To.Format(time.DateOnly),
	}
	for _, f := range p.Items {
		out.Items = append(out.Items, userFetchItem{
			IPMasked: f.IPMasked, Reveal: f.Reveal, RequestID: f.RequestID, UA: f.UserAgent, Family: f.Family, Result: f.Result,
			Format: f.Format, At: f.At, Ops: f.Ops, NodeCount: f.NodeCount, Bytes: f.Bytes, TokenPrefix: f.TokenPrefix,
		})
	}
	return out
}
