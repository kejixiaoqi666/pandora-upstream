package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type lookupRowsDTO[T any] struct {
	Rows    []T  `json:"rows"`
	HasMore bool `json:"has_more"`
}
type lookupGatewayDTO struct {
	SourceID string     `json:"source_id"`
	Kind     string     `json:"kind"`
	At       time.Time  `json:"at"`
	Action   *string    `json:"action"`
	UserID   *uuid.UUID `json:"user_id"`
	Email    string     `json:"email"`
}
type lookupFetchDTO struct {
	ID             uuid.UUID  `json:"id"`
	At             time.Time  `json:"at"`
	UserID         *uuid.UUID `json:"user_id"`
	Email          string     `json:"email"`
	SubscriptionID *uuid.UUID `json:"subscription_id"`
	CredentialID   *uuid.UUID `json:"credential_id"`
	UAFamily       string     `json:"ua_family"`
	Result         string     `json:"result"`
	Format         *string    `json:"format"`
	Ops            bool       `json:"ops"`
}
type requestLookupDTO struct {
	RequestID string                          `json:"request_id"`
	Gateway   lookupRowsDTO[lookupGatewayDTO] `json:"gateway"`
	Fetches   lookupRowsDTO[lookupFetchDTO]   `json:"fetches"`
}

func (h *Handler) requestLookup(c *gin.Context) {
	r, err := h.svc.LookupRequest(c.Request.Context(), c.Query("request_id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := requestLookupDTO{RequestID: r.RequestID,
		Gateway: lookupRowsDTO[lookupGatewayDTO]{Rows: make([]lookupGatewayDTO, 0, len(r.Gateway)), HasMore: r.MoreGateway},
		Fetches: lookupRowsDTO[lookupFetchDTO]{Rows: make([]lookupFetchDTO, 0, len(r.Fetches)), HasMore: r.MoreFetches},
	}
	email := func(id *uuid.UUID) string {
		if id == nil {
			return ""
		}
		return r.Emails[*id]
	}
	for _, g := range r.Gateway {
		out.Gateway.Rows = append(out.Gateway.Rows, lookupGatewayDTO{SourceID: g.SourceID, Kind: g.Kind, At: g.At, Action: g.Action, UserID: g.UserID, Email: email(g.UserID)})
	}
	for _, f := range r.Fetches {
		out.Fetches.Rows = append(out.Fetches.Rows, lookupFetchDTO{ID: f.ID, At: f.At, UserID: f.UserID, Email: email(f.UserID), SubscriptionID: f.SubscriptionID, CredentialID: f.CredentialID, UAFamily: f.UAFamily, Result: f.Result, Format: f.Format, Ops: f.Ops})
	}
	httpx.OK(c, out)
}
