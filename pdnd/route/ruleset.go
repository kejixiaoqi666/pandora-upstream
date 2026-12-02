package route

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

// RuleSet 是一份编译好的规则集：面板把 geoip / geosite 等大列表展开后按内容摘要下发，
// 配置文档里给它起名，规则用 rule_set 匹配器按名字引用。
//
// 一份规则集被多个节点、多条规则共用，所以只编译一次、只读；命中条件是
// 「目标域名命中其中任一域名类条目，或目标 IP 落在其中任一网段」。
type RuleSet struct {
	domains  map[string]bool
	suffixes *suffixSet
	keywords []string
	cidrs    *ipSet
}

// ruleSetDoc 是规则集内容的 JSON 形状（proto RuleSet.content）。
type ruleSetDoc struct {
	Domain        []string `json:"domain"`
	DomainSuffix  []string `json:"domain_suffix"`
	DomainKeyword []string `json:"domain_keyword"`
	IPCIDR        []string `json:"ip_cidr"`
}

// CompileRuleSet 解析并编译一份规则集内容。未知键、空值、坏网段都报错：
// 规则集是面板生成的，形状不对说明两端版本不一致，宁可不装也不静默少匹配。
func CompileRuleSet(content []byte) (*RuleSet, error) {
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.DisallowUnknownFields()
	var doc ruleSetDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("规则集不是合法的 JSON 对象: %w", err)
	}
	rs := &RuleSet{}
	clean := func(kind, s string) (string, error) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			return "", fmt.Errorf("规则集的 %s 含空值", kind)
		}
		return s, nil
	}
	for _, s := range doc.Domain {
		v, err := clean("domain", s)
		if err != nil {
			return nil, err
		}
		if rs.domains == nil {
			rs.domains = make(map[string]bool, len(doc.Domain))
		}
		rs.domains[v] = true
	}
	suffixes := make([]string, 0, len(doc.DomainSuffix))
	for _, s := range doc.DomainSuffix {
		v, err := clean("domain_suffix", s)
		if err != nil {
			return nil, err
		}
		suffixes = append(suffixes, strings.TrimPrefix(v, "."))
	}
	rs.suffixes = newSuffixSet(suffixes)
	for _, s := range doc.DomainKeyword {
		v, err := clean("domain_keyword", s)
		if err != nil {
			return nil, err
		}
		rs.keywords = append(rs.keywords, v)
	}
	prefixes := make([]netip.Prefix, 0, len(doc.IPCIDR))
	for _, s := range doc.IPCIDR {
		p, err := parseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("规则集的 ip_cidr: %w", err)
		}
		prefixes = append(prefixes, p)
	}
	rs.cidrs = newIPSet(prefixes)
	return rs, nil
}

// hasDomains 报告规则集里有没有域名类条目（决定没有域名的连接要不要嗅探）。
func (rs *RuleSet) hasDomains() bool {
	return len(rs.domains) > 0 || rs.suffixes != nil || len(rs.keywords) > 0
}

// match 报告连接是否命中这份规则集。domain 已小写、去掉末尾的点，可能为空；ip 可能无效。
func (rs *RuleSet) match(domain string, ip netip.Addr) bool {
	if domain != "" {
		if rs.domains[domain] {
			return true
		}
		if rs.suffixes != nil && rs.suffixes.match(domain) {
			return true
		}
		for _, k := range rs.keywords {
			if strings.Contains(domain, k) {
				return true
			}
		}
	}
	return rs.cidrs != nil && ip.IsValid() && rs.cidrs.contains(ip)
}
