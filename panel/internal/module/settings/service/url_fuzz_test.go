package service

import (
	"net/netip"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// FuzzURLAndDomainParsing 对回调地址、站点主域名解析及 SSRF 地址判定做模糊测试。
func FuzzURLAndDomainParsing(f *testing.F) {
	f.Add("https://panel.example.com")
	f.Add("http://127.0.0.1:8080/")
	f.Add("https://[::%25lo0]:443")
	f.Add("https://[::ffff:127.0.0.1]/")
	f.Add("https://169.254.169.254/latest/meta-data/")
	f.Add("https://user:pass@evil.com?x=1#frag")

	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = NormalizeNotifyBaseURL(raw)
		_, _ = normalizeSiteURL(raw, false)
		_, _ = normalizeSiteURL(raw, true)
		_ = safehttp.CheckDialAddr(raw)
		if ip, err := netip.ParseAddr(raw); err == nil {
			_ = safehttp.IsPublicAddr(ip)
		}
	})
}
