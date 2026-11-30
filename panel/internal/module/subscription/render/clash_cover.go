package render

// 伪装域名在 Stash 里的写法。Clash Meta 的 dns 段在 clash_meta.go（proxy-server-nameserver-policy）。

import (
	"bytes"
	"net/netip"
)

// coverLogLevelLine 是精简 Clash 模板（Premium、Stash）里 dns 段要插在后面的那一行。
const coverLogLevelLine = "log-level: info\n"

// stashCoverUsable 判断能不能给 Stash 写伪装域名：Stash 的 dns 段只有整份 proxy-server-nameserver（没有按域名指定的写法），
// 所有代理服务器域名都会去问私有 DoH，而它只认伪装域名，所以只在每个节点的地址要么是 IP 字面量、要么是伪装域名时才用。
func stashCoverUsable(real, info []Node, covers map[string]string) bool {
	for _, list := range [][]Node{real, info} {
		for _, n := range list {
			if covers[n.Host] != "" {
				continue
			}
			if _, err := netip.ParseAddr(n.Host); err != nil {
				return false
			}
		}
	}
	return len(covers) > 0
}

// withStashCoverDNS 把 dns 段插在内置模板的 log-level 行后面。依据 Stash 文档（stash.wiki 内置 DNS 服务）：
// proxy-server-nameserver 专门解析代理服务器的域名、不走代理规则，支持 DoH；default-nameserver 解析 DoH 服务器自己的域名，只能写 IP。
// 没有伪装域名时原样返回。
func withStashCoverDNS(body []byte, used map[string]struct{}, servers []string) []byte {
	if len(used) == 0 {
		return body
	}
	block := "dns:\n  default-nameserver: [223.5.5.5, 119.29.29.29]\n  proxy-server-nameserver: [" + joinQuoted(servers) + "]\n"
	return bytes.Replace(body, []byte(coverLogLevelLine), []byte(coverLogLevelLine+block), 1)
}

// coverNameservers 是伪装域名的解析列表：私有 DoH、备用 DoH，plain 为真时再加明文 DNS 备用
// （Stash 的 proxy-server-nameserver 文档只写了 DoH，所以 Stash 不带明文）。
func (rc renderCtx) coverNameservers(plain bool) []string {
	list := append([]string{rc.dohURL}, rc.dohBackups...)
	if plain {
		list = append(list, rc.dnsBackups...)
	}
	return list
}
