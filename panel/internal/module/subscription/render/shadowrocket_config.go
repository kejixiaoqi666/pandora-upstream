package render

// Shadowrocket 完整配置。它沿用 Shadowrocket 兼容的 Surge 风格配置语法，
// 与旧的 base64 URI 节点订阅分开，避免改变已有订阅行为。
const defaultShadowrocketConfigTemplate = `#!MANAGED-CONFIG {{subscribe_url}} interval=43200 strict=false

[General]
loglevel = notify
dns-server = system, 223.5.5.5, 119.29.29.29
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
	return renderManagedProfile(rc, defaultShadowrocketConfigTemplate, FormatShadowrocketConfig, nodeToSurge)
}
