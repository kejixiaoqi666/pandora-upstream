package route

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

// MaxRuleSetBytes 是一份规则集内容的上限。面板（node/service/rule_sets.go 的 maxRuleSetBytes）按同一个数拦：
// 一条 RuleSets 消息只装一份，要在通道单帧上限（nodeapi/framing.MaxFrame，4 MiB）内留出余量。
// 超过的整份拒收：节点不装，引用它的配置报 rule_set_missing。
const MaxRuleSetBytes = 3 << 20

// RuleSet 是一份编译好的规则集：面板把 geoip / geosite 等大列表展开后按内容摘要下发，
// 配置文档里给它起名，规则用 rule_set 匹配器按名字引用。
//
// 一份规则集被多个节点、多条规则共用，所以只编译一次、只读；命中条件是
// 「目标域名命中其中任一域名类条目，或目标 IP 落在其中任一网段」。
// 后缀与网段用 index.go 的索引（一份国家网段、域名分类动辄上万条），查找次数与条数无关或是对数级。
type RuleSet struct {
	domains  map[string]bool
	suffixes suffixSet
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

// CompileRuleSet 解析并编译一份规则集内容。超过上限、未知键、空值、坏网段都报错：
// 规则集是面板生成的，形状不对说明两端版本不一致，宁可不装也不静默少匹配。
func CompileRuleSet(content []byte) (*RuleSet, error) {
	if len(content) > MaxRuleSetBytes {
		return nil, fmt.Errorf("规则集 %d 字节，超过上限 %d 字节", len(content), MaxRuleSetBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.DisallowUnknownFields()
	var doc ruleSetDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("规则集不是合法的 JSON 对象: %w", err)
	}
	clean := func(kind, s string) (string, error) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			return "", fmt.Errorf("规则集的 %s 含空值", kind)
		}
		return s, nil
	}
	rs := &RuleSet{}
	var suffixes []string
	var cidrs []netip.Prefix
	for _, s := range doc.Domain {
		v, err := clean("domain", s)
		if err != nil {
			return nil, err
		}
		v = strings.TrimRight(v, ".")
		if v == "" {
			return nil, fmt.Errorf("规则集的 domain 含空值")
		}
		if rs.domains == nil {
			rs.domains = make(map[string]bool, len(doc.Domain))
		}
		rs.domains[v] = true
	}
	for _, s := range doc.DomainSuffix {
		v, err := clean("domain_suffix", s)
		if err != nil {
			return nil, err
		}
		v = strings.TrimRight(strings.TrimPrefix(v, "."), ".")
		if v == "" {
			return nil, fmt.Errorf("规则集的 domain_suffix 含空值")
		}
		suffixes = append(suffixes, v)
	}
	for _, s := range doc.DomainKeyword {
		v, err := clean("domain_keyword", s)
		if err != nil {
			return nil, err
		}
		rs.keywords = append(rs.keywords, v)
	}
	for _, s := range doc.IPCIDR {
		p, err := parseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("规则集的 ip_cidr: %w", err)
		}
		cidrs = append(cidrs, p)
	}
	rs.suffixes = newSuffixSet(suffixes)
	rs.cidrs = newIPSet(cidrs)
	return rs, nil
}

// hasDomains 报告规则集里有没有域名类条目（有才值得为它嗅探域名）。
func (rs *RuleSet) hasDomains() bool {
	return len(rs.domains) > 0 || len(rs.suffixes.small) > 0 || rs.suffixes.big != nil || len(rs.keywords) > 0
}

// match 报告连接是否命中这份规则集。domain 已小写、去掉末尾的点，可能为空；ip 可能无效。
func (rs *RuleSet) match(domain string, ip netip.Addr) bool {
	if domain != "" {
		if rs.domains[domain] {
			return true
		}
		// 与 Rule.matchDomain 同一个语义：后缀落在标签边界上
		for _, s := range rs.suffixes.small {
			if domain == s || (len(domain) > len(s) && strings.HasSuffix(domain, s) && domain[len(domain)-len(s)-1] == '.') {
				return true
			}
		}
		if rs.suffixes.big != nil && rs.suffixes.matchBig(domain) {
			return true
		}
		for _, k := range rs.keywords {
			if strings.Contains(domain, k) {
				return true
			}
		}
	}
	return ip.IsValid() && rs.cidrs != nil && rs.cidrs.contains(ip)
}
