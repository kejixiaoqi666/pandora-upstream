// Package domainrole 是域名分工：官网域名只给用户与后台，订阅域名只给订阅拉取，通信域名只给节点，支付域名只收支付渠道的回调。
// 请求落到哪一类由路径定（Classify），哪些主机属于哪一类由后台配置定（Hosts）。
//
// 规则：请求的主机属于某一类的域名、却不属于这个请求要的那一类，一律拒绝（回与「路径不存在」同形的 404）；
// 主机不在任何一类里（回环地址、直接用 IP 访问、健康检查）放行，那一层归 nginx 管。
// 四类域名是同一个时，请求的主机在每一类里都有，所以分工不起作用，缺省行为与分工之前相同。
package domainrole

import (
	"net"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"
)

// Role 是一个请求要的域名类别。
type Role int

const (
	// Site 是官网：用户端页面、用户端与后台接口。
	Site Role = iota
	// Subscription 是订阅：订阅拉取、私有 DoH、导入页点击上报、订阅域名探测、分销礼品卡兑换页、分销商分站。
	Subscription
	// Node 是通信：节点端一键安装（/pdnd/…）。节点 gRPC 不经 HTTP，在自己的端口上。
	Node
	// Payment 是支付：支付渠道的异步回调（/v1/webhooks/payments/…）。用户付款后的回跳仍回官网。
	Payment
)

// Classify 按方法之外的路径判断请求要哪一类域名。
func Classify(path string) Role {
	switch {
	case strings.HasPrefix(path, "/pdnd/"):
		return Node
	case strings.HasPrefix(path, "/v1/webhooks/payments/"):
		return Payment
	case path == "/v1/sub-probe":
		return Subscription
	case path == "/import" || path == "/redeem" || path == "/v1/redeem" || strings.HasPrefix(path, "/v1/redeem/"):
		// 分销礼品卡的公共兑换页与接口：在分销专用订阅域名上，不露站点品牌
		return Subscription
	case path == "/shop" || path == "/v1/shop" || strings.HasPrefix(path, "/v1/shop/"):
		// 分销商分站的页面与接口：同兑换页，在分销专用订阅域名或分销商自己的域名上
		return Subscription
	case path == "/api/v1/client/subscribe":
		// 旧版（Xboard）订阅地址兼容入口
		return Subscription
	case isSubscriptionPath(path):
		return Subscription
	}
	return Site
}

// isSubscriptionPath 判断 /<12 位十六进制前缀>/<令牌>[/dns-query|/e]，与订阅路由、nginx 的订阅正则同形。
func isSubscriptionPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return false
	}
	prefix, rest, ok := strings.Cut(rest, "/")
	if !ok || len(prefix) != 12 || !isHex(prefix) {
		return false
	}
	token, tail, _ := strings.Cut(rest, "/")
	if token == "" {
		return false
	}
	return tail == "" || tail == "dns-query" || tail == "e"
}

func isHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Hosts 是四类域名各自的主机集合（小写，不带端口）。
type Hosts struct {
	Site, Subscription, Node, Payment map[string]struct{}
}

// HostOf 取一个 URL 或 Host 头里的主机名：小写、去端口、IPv6/IPv4-mapped 规整、去末尾的点；取不出来返回空。
func HostOf(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	if i := strings.IndexAny(v, "/?#"); i >= 0 {
		v = v[:i]
	}
	if h, _, err := net.SplitHostPort(v); err == nil {
		v = h
	}
	v = strings.Trim(v, "[]")
	if ip, err := netip.ParseAddr(v); err == nil {
		return ip.WithZone("").Unmap().String()
	}
	return strings.TrimRight(strings.ToLower(v), ".")
}

func (h *Hosts) configured() bool {
	return len(h.Site) > 0 || len(h.Subscription) > 0 || len(h.Node) > 0 || len(h.Payment) > 0
}

// isMalformedHost 检查请求 Host 是否带逗号、空白、连续点、或非 IPv6 的残留冒号等异常形态，防止借畸形 Host 跌落到“不在任何角色”而被放行。
func isMalformedHost(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" {
		return false
	}
	if strings.ContainsAny(v, ", \t\r\n") || strings.Contains(v, "..") {
		return true
	}
	host := v
	if h, _, err := net.SplitHostPort(v); err == nil {
		host = h
	}
	if strings.HasPrefix(host, "[") || strings.HasSuffix(host, "]") {
		if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
			return true
		}
		inner := host[1 : len(host)-1]
		if _, err := netip.ParseAddr(inner); err != nil {
			return true
		}
		return false
	}
	if strings.Contains(host, ":") {
		// 裸 IPv6 合法；非 IPv6 却含冒号（如 foo:443:80）判为畸形
		if _, err := netip.ParseAddr(host); err != nil {
			return true
		}
	}
	return false
}

// Set 把若干 URL 或主机名收成集合。
func Set(values ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(values))
	for _, v := range values {
		if h := HostOf(v); h != "" {
			m[h] = struct{}{}
		}
	}
	return m
}

func (h *Hosts) of(r Role) map[string]struct{} {
	switch r {
	case Subscription:
		return h.Subscription
	case Node:
		return h.Node
	case Payment:
		return h.Payment
	}
	return h.Site
}

// Allow 判断这个主机能不能用来请求 r 这一类。
func (h *Hosts) Allow(r Role, host string) bool {
	if h.configured() && isMalformedHost(host) {
		return false
	}
	host = HostOf(host)
	if host == "" {
		return true
	}
	if _, ok := h.of(r)[host]; ok {
		return true
	}
	for _, other := range []Role{Site, Subscription, Node, Payment} {
		if other == r {
			continue
		}
		if _, ok := h.of(other)[host]; ok {
			return false
		}
	}
	return true
}

// exempt 是不管主机的路径：健康检查本机和监控在用。
func exempt(path string) bool {
	return path == "/healthz" || path == "/readyz"
}

// Middleware 按请求路径要的那一类检查主机；deny 写拒绝的响应（通常是 404 同形）。
// source 每个请求调一次，要便宜（读进程内快照）；返回 nil 当作不分工。
func Middleware(source func(c *gin.Context) *Hosts, deny gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if exempt(path) {
			c.Next()
			return
		}
		h := source(c)
		if h != nil {
			if (h.configured() && len(c.Request.Header.Values("Host")) > 1) || !h.Allow(Classify(path), c.Request.Host) {
				c.Abort()
				deny(c)
				return
			}
		}
		c.Next()
	}
}
