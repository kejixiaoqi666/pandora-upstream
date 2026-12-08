package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
)

// subscriptionLinkResponse 是用户端链接列表里的一条。
type subscriptionLinkResponse struct {
	SubscriptionID  string     `json:"subscription_id"`
	URL             string     `json:"url"`
	FetchCount      int64      `json:"fetch_count"`
	LastFetchedAt   *time.Time `json:"last_fetched_at"`
	DistinctSources int        `json:"distinct_sources_24h"`
	Expired         bool       `json:"expired"`
	// Import 是订阅导入限时的设置与这一份的导入窗口
	Import importWindowResponse `json:"import"`
}

// subscriptionLinksResponse 是用户端链接列表。
type subscriptionLinksResponse struct {
	Links []subscriptionLinkResponse `json:"links"`
}

// rotateLinkResponse 是用户端换链接的结果：新链接。
type rotateLinkResponse struct {
	URL string `json:"url"`
}

// nodePreviewResponse 是用户端线路预览里的一条。
type nodePreviewResponse struct {
	Name        string  `json:"name"`
	Protocol    string  `json:"protocol"`
	TrafficRate float64 `json:"traffic_rate"`
}

// nodesResponse 是用户端线路预览。
type nodesResponse struct {
	Count int                   `json:"count"`
	Nodes []nodePreviewResponse `json:"nodes"`
}

// usageDayResponse 是按日用量里的一天。
type usageDayResponse struct {
	Date  string `json:"date"`
	Bytes int64  `json:"bytes"`
}

// usageResponse 是用户端按日用量。
type usageResponse struct {
	Timezone      string             `json:"timezone"`
	PeriodStart   time.Time          `json:"period_start"`
	PeriodEnd     *time.Time         `json:"period_end"`
	Days          []usageDayResponse `json:"days"`
	TodayBytes    int64              `json:"today_bytes"`
	AvgDailyBytes int64              `json:"avg_daily_bytes"`
}

// adminRotateRequest 是后台换链接的请求：原因进审计。
type adminRotateRequest struct {
	Reason string `json:"reason"`
}

// adminRotateResponse 刻意没有令牌与链接：后台看不到用户的订阅地址。
type adminRotateResponse struct {
	OldRevoked bool   `json:"old_revoked"`
	UserEmail  string `json:"user_email"`
}

// toLinksResponse 映射链接列表；空时输出 []。
func toLinksResponse(in []service.Link) subscriptionLinksResponse {
	out := subscriptionLinksResponse{Links: make([]subscriptionLinkResponse, 0, len(in))}
	for _, l := range in {
		out.Links = append(out.Links, subscriptionLinkResponse{
			SubscriptionID:  l.SubscriptionID.String(),
			URL:             l.URL,
			FetchCount:      l.FetchCount,
			LastFetchedAt:   utcPtr(l.LastFetchedAt),
			DistinctSources: l.DistinctSources24h,
			Expired:         l.Expired,
			Import:          toImportWindowResponse(l.Import),
		})
	}
	return out
}

// toNodesResponse 映射线路预览；空时输出 []。
func toNodesResponse(in []service.NodePreview) nodesResponse {
	out := nodesResponse{Count: len(in), Nodes: make([]nodePreviewResponse, 0, len(in))}
	for _, n := range in {
		out.Nodes = append(out.Nodes, nodePreviewResponse{Name: n.Name, Protocol: n.Protocol, TrafficRate: n.TrafficRate})
	}
	return out
}

// toUsageResponse 映射按日用量；空时输出 []。
func toUsageResponse(u service.DailyUsage) usageResponse {
	out := usageResponse{
		Timezone:      u.Timezone,
		PeriodStart:   utc(u.PeriodStart),
		PeriodEnd:     utcPtr(u.PeriodEnd),
		Days:          make([]usageDayResponse, 0, len(u.Days)),
		TodayBytes:    u.TodayBytes,
		AvgDailyBytes: u.AvgDailyBytes,
	}
	for _, d := range u.Days {
		out.Days = append(out.Days, usageDayResponse{Date: d.Date, Bytes: d.Bytes})
	}
	return out
}

// adminRevealResponse 是后台查看订阅地址的回应（二次开发）：URL 含令牌，响应头要禁缓存。
type adminRevealResponse struct {
	UserEmail string `json:"user_email"`
	URL       string `json:"url"`
	// ImportOpenUntil：订阅导入限时开着时，这次复制同时开的导入窗口关到什么时候；没开为 null
	ImportOpenUntil *time.Time `json:"import_open_until"`
}

// importWindowResponse 是订阅导入限时的设置与这一份的导入窗口。mode：off / first / window。
type importWindowResponse struct {
	Mode      string     `json:"mode"`
	Minutes   int        `json:"minutes"`
	OpenUntil *time.Time `json:"open_until"`
}

func toImportWindowResponse(w service.ImportWindow) importWindowResponse {
	mode := w.Mode
	if mode == "" {
		mode = "off"
	}
	return importWindowResponse{Mode: mode, Minutes: w.Minutes, OpenUntil: utcPtr(w.OpenUntil)}
}

// adminTerminateResponse 是后台终止订阅的回应。
type adminTerminateResponse struct {
	Terminated bool   `json:"terminated"`
	UserEmail  string `json:"user_email"`
}
