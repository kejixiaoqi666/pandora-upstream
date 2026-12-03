package certs

import (
	"maps"
	"strings"

	"github.com/aegispanel/nodeagent/core"
)

// sameDNS 报告两份 DNS 验证配置是否相同（都为 nil 也算相同）。
func sameDNS(a, b *core.DNSChallenge) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Provider == b.Provider && maps.Equal(a.Env, b.Env)
}

// cloneDNS 深拷贝，免得调用方之后改 Env 影响管理器里正在用的那份。
func cloneDNS(d *core.DNSChallenge) *core.DNSChallenge {
	if d == nil {
		return nil
	}
	return &core.DNSChallenge{Provider: d.Provider, Env: maps.Clone(d.Env)}
}

// scrubSecrets 把文本里出现的凭据值抹成 ***：托管商接口的报错有时会把请求头或令牌原样带回来，
// 而错误详情会进日志和心跳上报（再显示在面板后台）。太短的值（少于 6 字符）不抹，免得把正常单词替换成星号。
func scrubSecrets(text string, dns *core.DNSChallenge) string {
	if dns == nil {
		return text
	}
	for _, value := range dns.Env {
		if len(strings.TrimSpace(value)) >= 6 {
			text = strings.ReplaceAll(text, value, "***")
		}
	}
	return text
}
