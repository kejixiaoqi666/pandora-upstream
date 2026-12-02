package service

import "strings"

// 订阅拉取的 UA 归类（2026-11-26，用户「订阅网关那边有很多平台的识别，都做精准」）：
// 参考旧订阅网关的链接预览表与脚本表，分成三类——
//   - uaPreview：聊天 / 社交软件抓链接预览（有人把订阅链接贴进了聊天），渠道写平台名；
//   - uaScript：脚本、命令行工具、爬虫、无头浏览器（非常规客户端拉订阅）；
//   - uaOther：认得出的订阅客户端、普通浏览器或没见过的 UA，不记。
//
// 只看 UA（调用方自己填的，可伪造）。2026-11-29 用户定：链接预览带令牌拉订阅直接拒收、只记拦截（伪装成预览只会让自己
// 拉不到，不会误伤正常客户端）；脚本类照常放行、只记一条观察；都不发预警、不进告警中心与 Telegram。
// 顺序有意义：预览先于客户端，客户端先于脚本——真客户端的 UA 里可能带 okhttp / java 之类的底层库名，
// 带了客户端名就不能算脚本；预览软件的内置浏览器 UA 里也常带 Mozilla，所以预览表优先。
type uaKind int

const (
	uaOther uaKind = iota
	uaPreview
	uaScript
)

// previewUAs 是（UA 小写片段，平台）。更具体的在前；一个平台可有多个片段。
// 国内：微信 / 企业微信 / 钉钉 / 飞书 / QQ / 微博 / 小红书 / 抖音 / 今日头条 / 百度 / 夸克 / UC / 支付宝 / 淘宝 / 知乎 / 哔哩哔哩 / 豆瓣 / 钉钉；
// 国外：Telegram / WhatsApp / Slack / Discord / Facebook / Twitter / LinkedIn / Skype / Line / Signal / Viber / Snapchat / Pinterest / Reddit / Teams / Zoom / Matrix。
var previewUAs = []struct{ needle, name string }{
	{"wxwork", "企业微信"},
	{"micromessenger", "微信"},
	{"weixin", "微信"},
	{"wechat", "微信"},
	{"dingtalk", "钉钉"},
	{"lark", "飞书"},
	{"feishu", "飞书"},
	{"mqqbrowser", "QQ"},
	{"qqbrowser", "QQ"},
	{"qq/", "QQ"},
	{"tencenttraveler", "QQ"},
	{"weibo", "微博"},
	{"xiaohongshu", "小红书"},
	{"xhsspider", "小红书"},
	{"bytespider", "字节跳动"},
	{"aweme", "抖音"},
	{"douyin", "抖音"},
	{"bytedance", "字节跳动"},
	{"baiduspider", "百度"},
	{"baiduboxapp", "百度"},
	{"quark", "夸克"},
	{"ucbrowser", "UC"},
	{"alipayclient", "支付宝"},
	{"aliapp", "支付宝"},
	{"alipay", "支付宝"},
	{"taobao", "淘宝"},
	{"zhihu", "知乎"},
	{"bilibili", "哔哩哔哩"},
	{"douban", "豆瓣"},
	{"telegrambot", "Telegram"},
	{"telegram", "Telegram"},
	{"whatsapp", "WhatsApp"},
	{"slackbot", "Slack"},
	{"slack-imgproxy", "Slack"},
	{"discordbot", "Discord"},
	{"facebookexternalhit", "Facebook"},
	{"facebot", "Facebook"},
	{"meta-externalagent", "Facebook"},
	{"twitterbot", "Twitter"},
	{"linkedinbot", "LinkedIn"},
	{"skypeuripreview", "Skype"},
	{"jp.naver.line", "Line"},
	{"vkshare", "VK"},
	{"pinterestbot", "Pinterest"},
	{"redditbot", "Reddit"},
	{"snapchat", "Snapchat"},
	{"viber", "Viber"},
	{"msteams", "Teams"},
	{"synapse", "Matrix"},
	{"embedly", "Embedly"},
	{"applebot", "Apple"},
	{"googlebot", "Google"},
	{"bingbot", "Bing"},
	{"yandex", "Yandex"},
}

// clientUAs 是真订阅客户端的 UA 片段（小写，匹配开头或任意位置均可，宁可放过不误报）。
var clientUAs = []string{
	"clash", "mihomo", "meta/", "stash", "shadowrocket", "quantumult", "loon", "surge", "sing-box", "sfa/", "sfi/", "sfm/",
	"hiddify", "nekobox", "nekoray", "v2ray", "v2box", "karing", "streisand", "pharos", "oixcloud", "husi", "hysteria",
	"flclash", "sparkle", "koala-clash", "clashmi", "anywhere", "nextin", "surfboard", "kitsunebi", "potatso", "rocket",
}

// scriptUAs 是工具、库、爬虫与自动化浏览器的 UA 片段（小写）。
var scriptUAs = []string{
	"curl/", "libcurl", "wget", "python", "aiohttp", "httpx", "urllib", "go-http-client", "okhttp", "java/", "apache-httpclient",
	"node-fetch", "axios", "undici", "got (", "superagent", "postman", "insomnia", "httpie", "powershell", "winhttp",
	"libwww", "perl", "ruby", "php/", "guzzle", "scrapy", "mechanize", "headless", "selenium", "playwright", "puppeteer",
	"phantomjs", "crawler", "spider", "scanner", "nmap", "masscan", "zgrab", "nuclei", "sqlmap", "bot",
}

// classifyScanUA 返回 UA 的类别与渠道（预览是平台名，脚本是工具名，其余空）。空 UA 算脚本（渠道「空 UA」）。
func classifyScanUA(ua string) (uaKind, string) {
	low := strings.ToLower(strings.TrimSpace(ua))
	if low == "" {
		return uaScript, "空 UA"
	}
	for _, p := range previewUAs {
		if strings.Contains(low, p.needle) {
			return uaPreview, p.name
		}
	}
	for _, c := range clientUAs {
		if strings.Contains(low, c) {
			return uaOther, ""
		}
	}
	for _, sc := range scriptUAs {
		if strings.Contains(low, sc) {
			return uaScript, scriptName(sc, low)
		}
	}
	return uaOther, ""
}

// isLinkPreview 判断 UA 是不是聊天 / 社交软件的链接预览抓取器（与 classifyScanUA 同一张表、同一先后）。
// 订阅拉取命中即拒收：预览抓取器从来不需要订阅内容。UA 可伪造，伪装成预览只会让自己拉不到，不会误伤正常客户端；
// 真有客户端 UA 撞上片段，后台把它加进 UA 放行名单即可豁免。
func isLinkPreview(ua string) bool {
	k, _ := classifyScanUA(ua)
	return k == uaPreview
}

// scriptName 给脚本类 UA 一个可读的工具名：取 UA 开头的产品名（curl/8.5.0 → curl），取不到用命中的片段。
func scriptName(needle, low string) string {
	head := low
	if i := strings.IndexAny(head, "/ ("); i > 0 {
		head = head[:i]
	}
	if head == "" || len(head) > 24 {
		return strings.Trim(needle, "/( ")
	}
	return head
}
