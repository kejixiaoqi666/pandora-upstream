package render

// sing-box 的伪装域名：出站 server 写伪装域名，出站自己的 domain_resolver 指向一个只给这些域名用的
// 私有 DoH 服务器（订阅链接下的 /dns-query）。实测 sing-box 1.13.21 与 1.14.4：解析走 DoH 的 POST，
// 路径带令牌；DoH 不通时解析直接失败，不回落到别的 DNS 服务器，所以不会把握手发给伪装域名背后的真实站点。
//
// 只给认得出内核版本且 >= 1.12 的官方 sing-box 客户端：domain_resolver 是 1.12 起的字段；Hiddify、Karing
// 这类第三方客户端只取订阅里的出站、DNS 用自己的，给它们写一个它们没有的 DNS 服务器 tag 会让整份配置
// 失效，宁可让它们照旧拿真实地址。

import (
	"net/netip"
	"net/url"
	"strconv"
)

const singboxDNSCoverTag = "dns-cover"

// singboxCoverDNS 是私有 DoH 服务器的连接信息，从订阅专属的 DoH 地址拆出来。
type singboxCoverDNS struct {
	host string
	port int
	path string
}

// server 是 dns.servers 里的一项。
func (c *singboxCoverDNS) server() map[string]any {
	m := map[string]any{"type": "https", "tag": singboxDNSCoverTag, "server": c.host, "server_port": c.port, "path": c.path}
	// DoH 服务器自己的域名用国内直连 DNS 解析：sing-box 1.14 要求域名形式的 DNS 服务器带 domain_resolver
	//（真实 sing-box check 报 missing domain resolver for domain server address）
	if _, err := netip.ParseAddr(c.host); err != nil {
		m["domain_resolver"] = singboxDNSDirectTag
	}
	return m
}

// resolver 是出站上的 domain_resolver：只解析这个出站自己的服务器地址，AAAA 回空与全局 DNS 同口径。
func singboxCoverResolver() map[string]any {
	return map[string]any{"server": singboxDNSCoverTag, "strategy": "ipv4_only"}
}

// singboxCoverFor 在这次渲染能用伪装域名时给出 DoH 服务器信息；否则返回 nil（节点照旧写真实地址）。
// 条件：有伪装域名表与 DoH 地址（https、有主机）、UA 里认得出 sing-box 内核且 >= 1.12。
func singboxCoverFor(rc renderCtx) *singboxCoverDNS {
	if len(rc.covers) == 0 || rc.dohURL == "" {
		return nil
	}
	if major, minor, ok := singboxCoreVersion(rc.ua); !ok || major < 1 || (major == 1 && minor < 12) {
		return nil
	}
	u, err := url.Parse(rc.dohURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil
	}
	port := 443
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil || port < 1 || port > 65535 {
			return nil
		}
	}
	return &singboxCoverDNS{host: u.Hostname(), port: port, path: u.EscapedPath()}
}
