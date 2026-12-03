package service

// 节点端二进制能用的 DNS-01 托管商清单：Hello.features 里的 "dns_providers_v1" 标记加每家一项 "dns:<正名>"
// （节点端 pdnd/panel/types.go 的 DNSProviderFeatures）。完整版节点端是全部托管商，瘦身版少 Route 53、Azure DNS、
// Google Cloud DNS、华为云、Linode。面板据此在下发一份节点端不认的 DNS 配置时记 WARN，让排障能直接指到原因；
// 配置照常下发，由节点端明确拒绝（原因码 dns_config_invalid，文案指向换完整版），不在面板侧悄悄不发。

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
)

const (
	// featureDNSProviders 是节点端「Hello 里带着托管商清单」的标记。
	featureDNSProviders = "dns_providers_v1"
	// dnsProviderPrefix 是清单里每一项的前缀。
	dnsProviderPrefix = "dns:"
)

// parseDNSProviders 取出 Hello.features 里的托管商清单。known 为假表示节点端没声明清单（旧版），
// 这时不能断定它不支持某家。
func parseDNSProviders(features []string) (providers map[string]bool, known bool) {
	if !slices.Contains(features, featureDNSProviders) {
		return nil, false
	}
	providers = map[string]bool{}
	for _, f := range features {
		if name, ok := strings.CutPrefix(f, dnsProviderPrefix); ok && name != "" {
			providers[name] = true
		}
	}
	return providers, true
}

// DNSProviderSupported 报告这台服务器的节点端二进制认不认某个 DNS-01 托管商；清单未知（旧版节点端）时按认处理。
func (s *Session) DNSProviderSupported(name string) bool {
	if !s.dnsKnown {
		return true
	}
	return s.dnsProviders[name]
}

// dnsChoice 是配置文档里与 DNS-01 有关的两个键；不解码 dns_env（那里是凭据）。
type dnsChoice struct {
	Challenge string `json:"cert_challenge"`
	Provider  string `json:"dns_provider"`
}

// warnUnsupportedDNS 对每个选了节点端二进制不含的托管商的新配置记一条 WARN（同一节点同一份配置只记一次）。
func (s *Session) warnUnsupportedDNS(ctx context.Context, docs []NodeConfigDoc) {
	if !s.dnsKnown {
		return
	}
	for _, d := range docs {
		var c dnsChoice
		if err := json.Unmarshal(d.JSON, &c); err != nil || !strings.EqualFold(c.Challenge, protocol.CertChallengeDNS) {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(c.Provider))
		if provider == "" || s.dnsProviders[provider] || !s.markDNSWarned(d.NodeID, d.SHA256) {
			continue
		}
		s.log(ctx).Warn("节点端二进制不含这份配置选的 DNS 托管商，节点端会拒绝；换完整版节点端，或改用别的托管商",
			zap.String("node_id", d.NodeID.String()), zap.String("dns_provider", provider))
	}
}

// markDNSWarned 记下已就这份配置警告过；已记过返回 false。
func (s *Session) markDNSWarned(nodeID uuid.UUID, sha string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dnsWarned[nodeID] == sha {
		return false
	}
	if s.dnsWarned == nil {
		s.dnsWarned = map[uuid.UUID]string{}
	}
	s.dnsWarned[nodeID] = sha
	return true
}
