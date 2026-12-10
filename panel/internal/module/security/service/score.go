package service

import (
	"fmt"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 风险评分：把几条便宜的线索加起来，到了线就处置。线索都是读得到的事实，不猜：
//   - 客户端标识：空、脚本库、浏览器、认不出的，各有分；已知的订阅客户端 0 分；
//   - 来源网络：机房 / 云厂商、公开扫描器、Tor 出口（只认高把握的分类）；
//   - 同一令牌 24 小时内换了很多个来源 IP（订阅被分享或泄露的典型样子）。
// 分数线在后台设置里，0 表示这一档不启用；缺省全 0，也就是不评分。

// 各线索的分值。数值是经验值：单独一条（认不出的客户端、浏览器）不足以到蜜罐线，几条叠起来才到。
const (
	pointsUAEmpty   = 40
	pointsUAScript  = 50
	pointsUABrowser = 25
	pointsUAUnknown = 15
	pointsDatacentr = 40
	pointsScanner   = 80
	pointsTor       = 25
	pointsManyIPs   = 40

	// manyIPsThreshold 是同一令牌 24 小时内的不同来源 IP 数达到多少算「很多」。
	manyIPsThreshold = 6
)

// 已知订阅客户端的标识关键词（小写）。命中即 0 分。
var clientKeywords = []string{
	"clash", "mihomo", "stash", "surge", "shadowrocket", "quantumult", "loon", "surfboard", "v2ray", "v2box",
	"sing-box", "singbox", "hiddify", "nekobox", "nekoray", "karing", "streisand", "flclash", "verge", "openclash", "passwall",
	"happ", "koala", "pharos", "anx", "sfa/", "sfi/", "sft/", "sfm/", "hutao", "meta/", "nextin", "oixcloud",
	"husi", "hysteria", "sparkle", "anywhere", "kitsunebi", "potatso", "rocket",
}

// 常见的脚本与命令行 HTTP 库（与 ua_kind.go 同口径并覆盖无头浏览器）。
var scriptKeywords = []string{
	"curl/", "libcurl", "wget", "python", "httpx", "aiohttp", "requests", "urllib", "go-http-client", "java/", "libwww", "httpclient",
	"apache-httpclient", "node-fetch", "axios", "undici", "got (", "superagent", "php/", "guzzle", "scrapy",
	"postman", "insomnia", "httpie", "ruby", "perl", "powershell", "winhttp", "mechanize",
	"headless", "selenium", "playwright", "puppeteer", "phantomjs", "masscan", "zgrab", "nmap", "nuclei", "sqlmap",
}

// uaPoints 返回客户端标识的分值与简称（给事件的 detail 用）。
func uaPoints(ua string) (int, string) {
	u := strings.ToLower(strings.TrimSpace(ua))
	switch {
	case u == "":
		return pointsUAEmpty, "ua_empty"
	case containsAny(u, clientKeywords):
		return 0, ""
	case containsAny(u, scriptKeywords):
		return pointsUAScript, "ua_script"
	case strings.Contains(u, "mozilla/"):
		return pointsUABrowser, "ua_browser"
	default:
		return pointsUAUnknown, "ua_unknown"
	}
}

// classPoints 返回来源网络的分值与简称；中把握的分类不加分。
func classPoints(c ipintel.Class) (int, string) {
	if c.Confidence != ipintel.ConfHigh {
		return 0, ""
	}
	switch c.Kind {
	case ipintel.KindScanner:
		return pointsScanner, "scanner"
	case ipintel.KindDatacenter:
		return pointsDatacentr, "datacenter"
	case ipintel.KindTor:
		return pointsTor, "tor"
	}
	return 0, ""
}

// scoreInput 是评分的全部输入。
type scoreInput struct {
	ua          string
	uaTrusted   bool // 管理员放行了这个 UA：不再按 UA 加分（UA 可伪造，来源分照算）
	class       ipintel.Class
	distinctIPs int  // 同一令牌 24 小时内的不同来源 IP 数；不知道为 0
	ownExit     bool // 自家出口：免除地点（机房/Tor）与多 IP 离散加分，UA 行为异常分仍照算
}

// score 把线索加起来；why 是命中的线索简称（按固定顺序）。
func score(in scoreInput) (total int, why []string) {
	if p, name := uaPoints(in.ua); p > 0 && !in.uaTrusted {
		total += p
		why = append(why, name)
	}
	if !in.ownExit {
		if p, name := classPoints(in.class); p > 0 {
			total += p
			why = append(why, name)
		}
		if in.distinctIPs >= manyIPsThreshold {
			total += pointsManyIPs
			why = append(why, fmt.Sprintf("ips_%d", in.distinctIPs))
		}
	}
	return total, why
}

// scoreVerdict 按分数线挑处置：拦截线 > 蜜罐线 > 观察线；线为 0 的那一档不启用。
func scoreVerdict(total, observe, honeypot, block int) (reason, kind string) {
	switch {
	case block > 0 && total >= block:
		return ReasonScoreBlock, kindBlock
	case honeypot > 0 && total >= honeypot:
		return ReasonScoreHoneypot, kindHoneypot
	case observe > 0 && total >= observe:
		return ReasonScoreObserve, kindObserve
	}
	return "", ""
}

// 处置种类（内部）。
const (
	kindBlock    = "block"
	kindHoneypot = "honeypot"
	kindObserve  = "observe"
)
