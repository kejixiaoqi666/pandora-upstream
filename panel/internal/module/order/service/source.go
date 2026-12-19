package service

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 下单来源（orders.source）：只是记录，不参与金额、履约与权限。
const (
	SourceUnknown  = ""         // 记来源之前的历史订单
	SourceWeb      = "web"      // 网页下单，明细是来源页的域名
	SourceClient   = "client"   // 客户端下单，明细是后台「客户端识别」规则的名称
	SourceAPI      = "api"      // 既不是认得的客户端、也没带来源页（直接调接口）
	SourceAdmin    = "admin"    // 后台人工开单
	SourceReseller = "reseller" // 分销中心
)

// sourceDetailMax 与库里 orders_source_detail_check 一致。
const sourceDetailMax = 64

// RequestOrigin 是建单请求自带的来源线索，由 handler 从请求头原样取来、service 归类。
// 都是调用方自己填的、可以伪造：只用来统计与排查，不拿来做任何判断。
type RequestOrigin struct {
	UserAgent string
	Origin    string // Origin 请求头
	Referer   string // Referer 请求头；Origin 为空或不是 http(s) 时才看
}

// OrderSourceRules 是客户端识别规则的读取面（属 settings）；*settingssvc.Service 直接满足。每次建单现查库。
type OrderSourceRules interface {
	OrderSource(ctx context.Context) (settingssvc.OrderSource, error)
}

// UseOrderSourceRules 接上客户端识别规则（启动装配时调用，不并发安全）。
func (s *Service) UseOrderSourceRules(r OrderSourceRules) { s.sourceRules = r }

// resolveSource 定一张待建订单的来源与明细：
// 人工单 admin；迟到款重买照抄原单；其余先按客户端识别规则认客户端，认不出取 Origin / Referer 的主机名算网页，都没有算 api；
// 分销单记 reseller，明细照样是认出的客户端名或域名。读规则失败只记 Warn、按没有规则：记录用的设置不能让下单失败。
func (s *Service) resolveSource(ctx context.Context, d draft) (string, string) {
	switch {
	case d.Manual != nil:
		return SourceAdmin, ""
	case d.SourceOf != nil:
		return d.SourceOf.Source, d.SourceOf.SourceDetail
	}
	o := d.Checkout.Origin
	kind, detail := SourceAPI, ""
	if client := s.matchClient(ctx, o.UserAgent); client != "" {
		kind, detail = SourceClient, client
	} else if host := originHost(o.Origin, o.Referer); host != "" {
		kind, detail = SourceWeb, host
	}
	if d.Reseller {
		kind = SourceReseller
	}
	return kind, clipRunes(detail, sourceDetailMax)
}

func (s *Service) matchClient(ctx context.Context, ua string) string {
	if s.sourceRules == nil || strings.TrimSpace(ua) == "" {
		return ""
	}
	rules, err := s.sourceRules.OrderSource(ctx)
	if err != nil {
		plog.From(ctx).Warn("order: 读客户端识别规则失败，这一单的来源不认客户端", zap.Error(err))
		return ""
	}
	return rules.MatchClientUA(ua)
}

// originHost 取 Origin（不行再取 Referer）的主机名，小写、不带端口；解不出或不是 http(s) 回空串。
func originHost(origin, referer string) string {
	for _, raw := range []string{origin, referer} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		if h := strings.ToLower(u.Hostname()); h != "" {
			return h
		}
	}
	return ""
}

// clipRunes 按字符数截断。
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
