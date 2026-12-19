package render

import (
	"bytes"
	"net/url"
	"strings"
)

// Shadowrocket 完整配置。它沿用 Shadowrocket 兼容的 Surge 风格配置语法，
// 与旧的 base64 URI 节点订阅分开，避免改变已有订阅行为。
const defaultShadowrocketConfigTemplate = `#!MANAGED-CONFIG {{subscribe_url}} interval=43200 strict=false

[General]
loglevel = notify
dns-server = https://223.5.5.5/dns-query, https://doh.pub/dns-query
dns-direct-system = false
ipv6 = false
skip-proxy = 127.0.0.1, 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, 100.64.0.0/10, localhost, *.local
proxy-test-url = http://www.gstatic.com/generate_204
internet-test-url = http://www.gstatic.com/generate_204
default-policy = 节点选择

[Proxy]
{{proxies}}

[Proxy Group]
{{proxy_groups}}

[Rule]
{{rules}}
GEOIP,CN,DIRECT
FINAL,节点选择
`

func renderShadowrocketConfig(rc renderCtx) ([]byte, string, int) {
	// 私有 DoH 只回答入口域名，不能作为普通网站的全局 DNS。
	u, err := url.Parse(rc.dohURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(rc.dohURL, " ,#\t\r\n") {
		return renderManagedProfile(rc, defaultShadowrocketConfigTemplate, FormatShadowrocketConfig, nodeToSurge)
	}
	used := make(map[string]struct{})
	line := func(n Node, uuid string) (string, string) {
		cover := rc.covers[n.Host]
		if cover == "" || strings.ContainsAny(cover, " ,;=#[]/\t\r\n") {
			return nodeToSurge(n, uuid)
		}
		n.Host = cover
		text, reason := nodeToSurge(n, uuid)
		if text != "" {
			used[cover] = struct{}{}
		}
		return text, reason
	}
	body, mime, count := renderManagedProfile(rc, defaultShadowrocketConfigTemplate, FormatShadowrocketConfig, line)
	if len(used) != 0 {
		body = bytes.Replace(body, []byte("[Proxy]\n"), withLoonCoverHost(nil, used, rc.dohURL), 1)
	}
	return body, mime, count
}
