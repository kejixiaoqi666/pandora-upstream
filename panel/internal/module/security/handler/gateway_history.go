package handler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
)

// gatewayHistoryService 只暴露只读归档；导入与撤回只允许服务器本地 CLI。
type gatewayHistoryService interface {
	ListGatewayHistory(context.Context, service.GatewayHistoryFilter) (service.GatewayHistoryList, error)
}

type gatewayHistoryDTO struct {
	SourceID      string          `json:"source_id"`
	BatchID       uuid.UUID       `json:"batch_id"`
	RequestID     *string         `json:"request_id"`
	Kind          string          `json:"kind"`
	At            time.Time       `json:"at"`
	UserID        *uuid.UUID      `json:"user_id"`
	Email         string          `json:"email"`
	IP            string          `json:"ip"`
	SourceQuality string          `json:"source_quality"`
	Summary       string          `json:"summary"`
	Evidence      json.RawMessage `json:"evidence"`
	SHA256        string          `json:"sha256"`
}

type gatewayHistorySummaryDTO struct {
	Total     int64 `json:"total"`
	Recorded  int64 `json:"recorded"`
	Loopback  int64 `json:"loopback"`
	Private   int64 `json:"private"`
	Unknown   int64 `json:"unknown"`
	Linked    int64 `json:"linked"`
	Anonymous int64 `json:"anonymous"`
	Accounts  int64 `json:"accounts"`
}

type gatewayHistoryResponse struct {
	Rows    []gatewayHistoryDTO      `json:"rows"`
	Total   int64                    `json:"total"`
	Summary gatewayHistorySummaryDTO `json:"summary"`
}

func (h *Handler) gatewayHistory(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, 200)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f := service.GatewayHistoryFilter{Kind: c.Query("kind"), IP: c.Query("ip"), Anonymous: c.Query("anonymous"), Limit: limit, Offset: offset}
	if raw := c.Query("user_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"user_id": "账号编号格式不正确"}))
			return
		}
		f.UserID = &id
	}
	svc, ok := h.svc.(gatewayHistoryService)
	if !ok {
		httpx.Fail(c, errs.New(errs.Unavailable))
		return
	}
	r, err := svc.ListGatewayHistory(c.Request.Context(), f)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := gatewayHistoryResponse{Rows: []gatewayHistoryDTO{}, Total: r.Total, Summary: gatewayHistorySummaryDTO{Total: r.Summary.Total, Recorded: r.Summary.Recorded, Loopback: r.Summary.Loopback, Private: r.Summary.Private, Unknown: r.Summary.Unknown, Linked: r.Summary.Linked, Anonymous: r.Summary.Anonymous, Accounts: r.Summary.Accounts}}
	for _, x := range r.Rows {
		out.Rows = append(out.Rows, gatewayHistoryDTO{SourceID: x.SourceID, BatchID: x.BatchID, RequestID: x.RequestID, Kind: x.Kind, At: x.At, UserID: x.UserID, Email: x.Email, IP: x.IP, SourceQuality: x.SourceQuality, Summary: x.Summary, Evidence: x.Evidence, SHA256: x.SHA256})
	}
	httpx.OK(c, out)
}
