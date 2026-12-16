package service

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// 必须所有地址都落在目标的公网地址内，不能混入另一个 A 或 AAAA。
func pointsTo(ips, target []netip.Addr) bool {
	for _, ip := range ips {
		if !safehttp.IsPublicAddr(ip) || !slices.Contains(target, ip) {
			return false
		}
	}
	return len(ips) > 0
}

// 固定已查过的地址，避免连接时重新解析。每个地址都必须提供受信任且覆盖该域名的证书。
func probeShop(ctx context.Context, v ShopDomain) (bool, time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	r := net.DefaultResolver
	txt, err := r.LookupTXT(ctx, v.TXTName+".")
	if err != nil || !slices.Contains(txt, v.TXTValue) {
		return false, time.Time{}
	}
	target, err := r.LookupNetIP(ctx, "ip", v.Target+".")
	if err != nil {
		return false, time.Time{}
	}
	ips, err := r.LookupNetIP(ctx, "ip", v.Host+".")
	if err != nil || !pointsTo(ips, target) {
		return false, time.Time{}
	}
	// HEAD 在店铺边缘直接返回 405，不访问 Go。仅有 CDN 的通配证书并不说明店铺入口已接通。
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+v.Host+"/redeem", nil)
	if err != nil {
		return false, time.Time{}
	}
	var expiry time.Time
	for _, ip := range ips {
		tr := http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 16384, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.String(), "443"))
		}}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			return true, time.Time{}
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("X-Pandora-Shop") != v.Host {
			return true, time.Time{}
		}
		for _, cert := range resp.TLS.VerifiedChains[0] {
			if expiry.IsZero() || cert.NotAfter.Before(expiry) {
				expiry = cert.NotAfter
			}
		}
	}
	return true, expiry
}
