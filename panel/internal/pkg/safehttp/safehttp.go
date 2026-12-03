// Package safehttp 提供防 SSRF 的外部 HTTP 客户端（支付渠道适配器与 settings 的主域名连通核对共用）：不走环境代理、不跟随跳转、拨号时按真实 IP 拦非公网地址（防 SSRF 与 DNS 重绑定）。
package safehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const (
	// Timeout 是单次外部 HTTP 请求的最大超时时间（含拨号、TLS、等响应头与读完）。
	// 发起支付时 CoinPayments 冷缓存要连发两次，两次加起来要落在 payment 的建单期限（12 秒）里，所以取 6 秒。
	Timeout = 6 * time.Second
	// MaxResponseBytes 是响应体允许读取的最大字节数（256 KiB）。
	MaxResponseBytes = 256 * 1024
)

// 两个共用客户端（按是否允许内网分）：适配器每次回调、建单、查单都会重建，共用才能复用连接，
// 也不会每次丢下一个带空闲连接的 Transport 等 90 秒才关。http.Client 可以并发使用。
var (
	publicClient  = newClient(false)
	privateClient = newClient(true)
)

// Client 返回防 SSRF 的共用 HTTP 客户端：不走环境代理、不跟随跳转；
// 不允许内网时在拨号那一刻按真正要连的 IP 拦截（防 DNS 重绑定：解析结果在检查与连接之间被换掉）。
func Client(allowPrivate bool) *http.Client {
	if allowPrivate {
		return privateClient
	}
	return publicClient
}

func newClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			return CheckDialAddr(address)
		}
	}
	transport := &http.Transport{
		Proxy:                 nil, // 走代理时拦截的就成了代理地址，所以不用环境代理
		DialContext:           dialNoAddr(dialer.DialContext),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: Timeout,
	}
	return &http.Client{
		Timeout:   Timeout,
		Transport: transport,
		// 不跟随跳转：支付接口的响应应当直出，跳转多半意味着被劫持或配错
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// blockedPrefixes 是 netip 判断函数之外还要拦的网段。与 pdnd core/publicdial.go 的 nonPublicPrefixes
// 同一张表（两端各写一份，见 .agents/rules/cross-module-contracts.md）。
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // 「本网络」
	netip.MustParsePrefix("100.64.0.0/10"),  // 运营商级 NAT，部分云的元数据地址在这里
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF 协议分配
	netip.MustParsePrefix("198.18.0.0/15"),  // 基准测试网段
	netip.MustParsePrefix("240.0.0.0/4"),    // 保留与广播
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64，可映射到任意 IPv4（含内网）
	netip.MustParsePrefix("64:ff9b:1::/48"), // 本地 NAT64（RFC 8215）
	netip.MustParsePrefix("2002::/16"),      // 6to4，地址里嵌着 IPv4
	netip.MustParsePrefix("2001::/32"),      // Teredo，地址里嵌着 IPv4
	netip.MustParsePrefix("::/96"),          // IPv4 兼容地址（已废弃），地址里嵌着 IPv4
	netip.MustParsePrefix("fec0::/10"),      // 站点本地（已废弃），有的内网还在用
}

// BlockedError 是拨号时拦下非公网地址的错误。Error() 不带地址：这类错误会经接口回给管理员（支付渠道测试连通、
// Webhook 发送测试、主域名核对），带上地址就等于把域名解析到的内网地址告诉了填地址的人；要排查时从 Addr 取，只进日志。
type BlockedError struct{ Addr string }

func (e *BlockedError) Error() string { return "safehttp: 拒绝连接非公网地址" }

// CheckDialAddr 拒绝连向非公网地址：环回、私网（含 IPv6 ULA fc00::/7）、链路本地（含 169.254.169.254 元数据、fe80::/10）、
// 未指定、组播，以及 blockedPrefixes。address 是拨号时的 ip:port，已经是解析后的地址。拒绝时返回 *BlockedError。
func CheckDialAddr(address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return &BlockedError{Addr: address}
	}
	if ip := ap.Addr().Unmap(); !IsPublicAddr(ip) {
		return &BlockedError{Addr: ip.String()}
	}
	return nil
}

// dialError 换掉 net.OpError 的文案：OpError 会写出解析后的 IP（dial tcp 10.0.0.1:443: …），这里只留原因；
// Unwrap 仍给原错误，errors.As、超时判断照常。
type dialError struct {
	msg string
	err *net.OpError
}

func (e *dialError) Error() string   { return e.msg }
func (e *dialError) Unwrap() error   { return e.err }
func (e *dialError) Timeout() bool   { return e.err.Timeout() }
func (e *dialError) Temporary() bool { return false }

// dialNoAddr 包一层拨号：被拦下时直接返回 *BlockedError，别的拨号失败去掉地址只留原因。
func dialNoAddr(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err == nil {
			return conn, nil
		}
		var be *BlockedError
		if errors.As(err, &be) {
			return nil, be
		}
		var op *net.OpError
		if !errors.As(err, &op) {
			return nil, err
		}
		var dns *net.DNSError
		switch {
		case errors.As(err, &dns):
			return nil, &dialError{msg: "safehttp: 解析域名失败", err: op}
		case op.Timeout():
			return nil, &dialError{msg: "safehttp: 连接超时", err: op}
		default:
			return nil, &dialError{msg: "safehttp: 连接失败：" + op.Err.Error(), err: op}
		}
	}
}

// IsPublicAddr 报告 ip 是不是公网地址，与 CheckDialAddr 同一张表（IPv4 映射的 IPv6 地址按 IPv4 判）。
// 先去掉 IPv6 zone 再判：带 zone 的地址前缀匹配与 IsUnspecified 都不命中（[::%lo] 会连到本机），
// 与 pdnd core.IsPublicAddr 同口径。
// 别处要判「这是不是公网来源」（如自动封禁不封自己）也用它，不另写一份。
func IsPublicAddr(ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// ReadBody 读取 HTTP 响应体，限制最大读取 MaxResponseBytes 字节。
// 超过 MaxResponseBytes 会返回错误。
func ReadBody(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxResponseBytes {
		return nil, errors.New("safehttp: 响应超过 256 KiB")
	}
	return data, nil
}
