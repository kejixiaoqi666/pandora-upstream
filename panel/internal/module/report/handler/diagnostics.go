package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

type diagnosticFieldResponse struct {
	Section string `json:"section"`
	Key     string `json:"key"`
	Label   string `json:"label"`
	Value   string `json:"value"`
	Unit    string `json:"unit"`
	Source  string `json:"source"`
	State   string `json:"state"`
}
type diagnosticsResponse struct {
	ObservedAt time.Time                 `json:"observed_at"`
	Fields     []diagnosticFieldResponse `json:"fields"`
}

func diagnosticsFrom(d service.Diagnostics) diagnosticsResponse {
	out := diagnosticsResponse{ObservedAt: d.ObservedAt, Fields: make([]diagnosticFieldResponse, 0, len(d.Fields))}
	for _, f := range d.Fields {
		out.Fields = append(out.Fields, diagnosticFieldResponse{Section: f.Section, Key: f.Key, Label: f.Label, Value: f.Value, Unit: f.Unit, Source: f.Source, State: f.State})
	}
	return out
}
func (h *Handler) diagnostics(c *gin.Context) {
	d, err := h.svc.Diagnostics(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, diagnosticsFrom(d))
}
