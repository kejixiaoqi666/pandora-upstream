package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 蜜罐假订阅：防御中心判定为可疑、且处置是「给假订阅」时，用它代替真实订阅。
// 格式与真订阅同形（按客户端标识挑，分流组取拉取快照里开着的那几组，与真订阅一样），节点是几条看着正常、实际指向文档保留地址（RFC 5737 的 TEST-NET）的占位线路，
// 连上去不通；不读库里的订阅与节点，所以不会泄露任何真实入口，也不认令牌、不计流量。
// 落地国家照名字填，排除香港的分流组（Claude、Antigravity）与真订阅一样不收「香港」那条。
var decoyNodes = []render.Node{
	{Name: "香港 IEPL 01", Type: "shadowsocks", Host: "192.0.2.17", CountryCode: "HK", Port: 18443, Config: map[string]any{"method": "aes-256-gcm"}, TrafficRate: 1},
	{Name: "日本 东京 02", Type: "shadowsocks", Host: "198.51.100.23", CountryCode: "JP", Port: 28443, Config: map[string]any{"method": "aes-256-gcm"}, TrafficRate: 1},
	{Name: "新加坡 03", Type: "shadowsocks", Host: "203.0.113.41", CountryCode: "SG", Port: 38443, Config: map[string]any{"method": "aes-256-gcm"}, TrafficRate: 1},
	{Name: "美国 洛杉矶 04", Type: "shadowsocks", Host: "192.0.2.88", CountryCode: "US", Port: 48443, Config: map[string]any{"method": "aes-256-gcm"}, TrafficRate: 1.5},
}

// DecoyRequest 是假订阅的入参。
type DecoyRequest struct {
	// Target 是显式指定的格式参数（与真订阅同一个 target、flag、type 查询参数），可空
	Target string
}

// Decoy 渲染一份假订阅。
func (s *Service) Decoy(ctx context.Context, req DecoyRequest) (PullResult, error) {
	ua := reqmeta.From(ctx).UserAgent
	format := render.DetectFormat(ua, req.Target)
	site, err := s.settings.Site(ctx)
	if err != nil {
		return PullResult{}, err
	}
	now := s.clock()
	// 分流组与真订阅同一份快照：站点开着分流组而假订阅没有，客户端一比就知道自己拿的是假的
	var ruleGroups []render.RuleGroup
	if s.delivery != nil {
		ex, err := s.extras.get(ctx, s.delivery.Extras, extrasSource{s}, now)
		if err != nil {
			return PullResult{}, err
		}
		ruleGroups = ex.ruleGroups
	}
	body, ctype, _ := render.RenderRequest(render.Request{
		Format:     format,
		Nodes:      decoyNodes,
		ProxyUUID:  uuid.NewString(),
		UA:         ua,
		Status:     render.Status{Total: 200 << 30, Expire: now.Add(90 * 24 * time.Hour), Loc: siteLocation(site.Timezone)},
		RuleGroups: ruleGroups,
	})
	return PullResult{
		Body:                body,
		ContentType:         ctype,
		Userinfo:            Userinfo{Upload: 0, Download: 3 << 30, Total: 200 << 30, Expire: now.Add(90 * 24 * time.Hour).Unix()},
		UpdateIntervalHours: 12,
		ContentDisposition:  render.ContentDisposition(render.ProfileName(site.Name, "", "")),
	}, nil
}
