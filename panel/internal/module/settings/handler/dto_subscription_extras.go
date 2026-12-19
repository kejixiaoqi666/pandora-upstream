package handler

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// SubscriptionExtrasSettings 是订阅附加设置用到的 service 方法。
type SubscriptionExtrasSettings interface {
	SubscriptionExtras(ctx context.Context) (service.SubscriptionExtras, error)
	SetSubscriptionExtras(ctx context.Context, u service.SubscriptionExtrasUpdate) error
	SubscriptionFetchLimit(ctx context.Context) (int, error)
}

type hostRewriteDTO struct {
	Find    string   `json:"find"`
	Replace string   `json:"replace"`
	Formats []string `json:"formats"`
	Enabled bool     `json:"enabled"`
	Note    string   `json:"note"`
}

type subscriptionExtrasResponse struct {
	InfoNodes         bool             `json:"info_nodes"`
	ProtocolPrefix    bool             `json:"protocol_prefix"`
	ClashFakeIP       bool             `json:"clash_fake_ip"`
	ClashMetaDNS      string           `json:"clash_meta_dns"`
	FetchLimitPerHour int              `json:"fetch_limit_per_hour"`
	HostRewrites      []hostRewriteDTO `json:"host_rewrites"`
	ImportShortlink   string           `json:"import_shortlink_url"`
	ImportTelegram    string           `json:"import_telegram_url"`
	ImportGuard       string           `json:"import_guard"`
	ImportGuardMins   int              `json:"import_guard_minutes"`
}

type setSubscriptionExtrasRequest struct {
	InfoNodes         *bool             `json:"info_nodes"`
	ProtocolPrefix    *bool             `json:"protocol_prefix"`
	ClashFakeIP       *bool             `json:"clash_fake_ip"`
	ClashMetaDNS      *string           `json:"clash_meta_dns"`
	FetchLimitPerHour *int              `json:"fetch_limit_per_hour"`
	HostRewrites      *[]hostRewriteDTO `json:"host_rewrites"`
	ImportShortlink   *string           `json:"import_shortlink_url"`
	ImportTelegram    *string           `json:"import_telegram_url"`
	ImportGuard       *string           `json:"import_guard"`
	ImportGuardMins   *int              `json:"import_guard_minutes"`
}

func subscriptionExtrasToResponse(e service.SubscriptionExtras, fetchLimit int) subscriptionExtrasResponse {
	rewrites := make([]hostRewriteDTO, len(e.HostRewrites))
	for i, r := range e.HostRewrites {
		rewrites[i] = hostRewriteDTO{Find: r.Find, Replace: r.Replace, Formats: r.Formats, Enabled: r.Enabled, Note: r.Note}
	}
	return subscriptionExtrasResponse{
		InfoNodes:         e.InfoNodes,
		ProtocolPrefix:    e.ProtocolPrefix,
		ClashFakeIP:       e.ClashFakeIP,
		ClashMetaDNS:      e.ClashMetaDNS,
		FetchLimitPerHour: fetchLimit,
		HostRewrites:      rewrites,
		ImportShortlink:   e.ImportShortlinkURL,
		ImportTelegram:    e.ImportTelegramURL,
		ImportGuard:       e.ImportGuard,
		ImportGuardMins:   e.ImportGuardMinutes,
	}
}

func (h *Handler) getSubscriptionExtras(c *gin.Context) {
	ctx := c.Request.Context()
	e, err := h.svc.SubscriptionExtras(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	fetchLimit, err := h.svc.SubscriptionFetchLimit(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, subscriptionExtrasToResponse(e, fetchLimit))
}

func (h *Handler) setSubscriptionExtras(c *gin.Context) {
	ctx := c.Request.Context()
	var req setSubscriptionExtrasRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	update := service.SubscriptionExtrasUpdate{
		InfoNodes:          req.InfoNodes,
		ProtocolPrefix:     req.ProtocolPrefix,
		ClashFakeIP:        req.ClashFakeIP,
		ClashMetaDNS:       req.ClashMetaDNS,
		FetchLimitPerHour:  req.FetchLimitPerHour,
		ImportShortlinkURL: req.ImportShortlink,
		ImportTelegramURL:  req.ImportTelegram,
		ImportGuard:        req.ImportGuard,
		ImportGuardMinutes: req.ImportGuardMins,
	}
	if req.HostRewrites != nil {
		rules := make([]service.HostRewrite, len(*req.HostRewrites))
		for i, r := range *req.HostRewrites {
			rules[i] = service.HostRewrite{Find: r.Find, Replace: r.Replace, Formats: r.Formats, Enabled: r.Enabled, Note: r.Note}
		}
		update.HostRewrites = &rules
	}
	if err := h.svc.SetSubscriptionExtras(ctx, update); err != nil {
		httpx.Fail(c, err)
		return
	}
	e, err := h.svc.SubscriptionExtras(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	fetchLimit, err := h.svc.SubscriptionFetchLimit(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, subscriptionExtrasToResponse(e, fetchLimit))
}
