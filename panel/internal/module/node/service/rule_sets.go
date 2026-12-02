package service

// 分流规则集（pdnd 批 1c）：路由条件 geoip / geosite 在配置文档里改写成 rule_set 引用，规则集内容由会话按摘要补发
// （节点只认 rule_sets_v1，见 .claude/rules/pdnd-node-panel.md）。geoip 的网段来自外部城市库，按国家在后台算好
// （pkg/geoip 的 CountrySets）；private 是固定的内网与保留段。geosite 来自 v2fly 域名表（geosite.go）。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// FeatureRuleSets 是节点端能收规则集（RuleSets 消息、配置文档 rule_sets、rule_set 匹配器）的能力名，与 pdnd `panel/types.go` 同值。
const FeatureRuleSets = "rule_sets_v1"

// maxRuleSetBytes 是单个规则集内容的上限：一条 RuleSets 消息只装一个规则集，要在单帧上限（4 MiB）内留出余量。
const maxRuleSetBytes = 3 << 20

// geoIPPrivate 是 geoip 条件里表示内网与保留段的特殊值。
const geoIPPrivate = "private"

// nodeRuleSetsUnsupportedMsg 是服务器不支持规则集时给后台看的原因。
const nodeRuleSetsUnsupportedMsg = "这台服务器的节点端版本不支持 geoip / geosite 分流条件（要求服务器上所有在线机器都升级到支持规则集的版本）"

// errRuleSetPending：geoip 网段还在后台计算，这一轮先不给这台服务器发配置（不是配置错误，节点照旧跑现有配置）。
var errRuleSetPending = errors.New("geoip 数据准备中")

// RuleSetData 是一份规则集：内容（JSON，键见 pdnd route/ruleset.go）与其 SHA-256（小写 hex）。Content 被共享，只读。
type RuleSetData struct {
	SHA256  string
	Content []byte
}

// GeoIPSets 是按国家取网段的端口（pkg/geoip 的 CountrySets 实现）。可选：没装配（面板没有外部城市库）时 geoip 条件的节点跳过并写原因。
type GeoIPSets interface {
	// CountryPrefixes 返回国家（两位码）合并后的网段与库版本；ready=false 表示还在后台算，算好后调 OnReady 登记的回调；
	// err 非空表示还没有结果且后台遍历失败（会重试），这时节点跳过并写原因，不卡住整台服务器。
	CountryPrefixes(code string) (prefixes []netip.Prefix, version int64, ready bool, err error)
	OnReady(fn func())
}

// UseGeoIPSets 只在启动装配时调用（不并发安全）。算好一轮就让会话重算配置，补上这期间暂缓的服务器。
func (s *Service) UseGeoIPSets(g GeoIPSets) {
	s.geoSets = g
	g.OnReady(func() {
		if s.sessions != nil {
			s.sessions.ConfigChanged()
		}
	})
}

// ruleSetCache 按（条件值, 数据版本）缓存编码好的规则集：同一版本只编码、摘要一次。
type ruleSetCache struct {
	mu   sync.Mutex
	sets map[string]cachedRuleSet
}

type cachedRuleSet struct {
	version string
	data    RuleSetData
	err     error
}

func (c *ruleSetCache) get(key, version string) (cachedRuleSet, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hit, ok := c.sets[key]
	return hit, ok && hit.version == version
}

func (c *ruleSetCache) put(key string, v cachedRuleSet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sets == nil {
		c.sets = map[string]cachedRuleSet{}
	}
	c.sets[key] = v
}

// privateCIDRs 是 geoip private 的网段：内网、回环、链路本地、运营商级 NAT、基准测试、组播与保留段。
var privateCIDRs = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3",
	"::/127", "fc00::/7", "fe80::/10", "ff00::/8",
}

var privateRuleSet = sync.OnceValue(func() RuleSetData {
	data, _ := encodeRuleSet(privateCIDRs)
	return data
})

// encodeRuleSet 把网段编码成规则集内容并算摘要。
func encodeRuleSet(cidrs []string) (RuleSetData, error) {
	body, err := json.Marshal(struct {
		IPCIDR []string `json:"ip_cidr"`
	}{IPCIDR: cidrs})
	if err != nil {
		return RuleSetData{}, err
	}
	sum := sha256.Sum256(body)
	return RuleSetData{SHA256: hex.EncodeToString(sum[:]), Content: body}, nil
}

// geoIPRuleSet 返回一个 geoip 值（小写国家码或 private）的规则集。还在后台算时返回 errRuleSetPending。
func (s *Service) geoIPRuleSet(code string) (RuleSetData, error) {
	if code == geoIPPrivate {
		return privateRuleSet(), nil
	}
	if s.geoSets == nil {
		return RuleSetData{}, errors.New("面板没有 geoip 数据库（外部城市库），不能用 geoip 分流条件")
	}
	prefixes, version, ready, err := s.geoSets.CountryPrefixes(code)
	if err != nil {
		return RuleSetData{}, fmt.Errorf("geoip 数据读取失败（后台会重试）：%w", err)
	}
	if !ready {
		return RuleSetData{}, errRuleSetPending
	}
	key, ver := "geoip:"+code, strconv.FormatInt(version, 10)
	if hit, ok := s.ruleSets.get(key, ver); ok {
		return hit.data, hit.err
	}
	cidrs := make([]string, len(prefixes))
	for i, p := range prefixes {
		cidrs[i] = p.String()
	}
	data, err := encodeRuleSet(cidrs)
	if err == nil && len(data.Content) > maxRuleSetBytes {
		data, err = RuleSetData{}, fmt.Errorf("geoip %s 的网段太多（%d 条，%d 字节，上限 %d 字节），不能用作分流条件", code, len(cidrs), len(data.Content), maxRuleSetBytes)
	}
	s.ruleSets.put(key, cachedRuleSet{version: ver, data: data, err: err})
	return data, err
}

// ruleSetResolver 按条件（geoip / geosite）与值取规则集；buildNodeConfigDoc 经它改写这两类条件（测试换成桩）。
type ruleSetResolver func(kind, value string) (RuleSetData, error)

// ruleSetKinds 是改写成规则集的路由条件，规则集名是「条件-值」。
var ruleSetKinds = []string{"geoip", "geosite"}

// ruleSetResolverFor 返回一轮配置组装用的 ruleSetResolver：第一次遇到 geosite 条件时同步一次库里的域名表（syncGeoSite），
// 没用 geosite 的组装不多查库。
func (s *Service) ruleSetResolverFor(ctx context.Context) ruleSetResolver {
	var once sync.Once
	return func(kind, value string) (RuleSetData, error) {
		if kind == "geosite" {
			once.Do(func() { s.syncGeoSite(ctx) })
		}
		return s.resolveRuleSet(kind, value)
	}
}

// resolveRuleSet 按已加载的数据取规则集（geosite 不查库，用已同步好的）。
func (s *Service) resolveRuleSet(kind, value string) (RuleSetData, error) {
	if kind == "geosite" {
		return s.geoSiteRuleSet(value)
	}
	return s.geoIPRuleSet(value)
}

// ruleSetValues 取出 geoip / geosite 条件的值（规范成小写、去重、按出现顺序）。
func ruleSetValues(v any) []string {
	var raw []string
	switch x := v.(type) {
	case string:
		raw = []string{x}
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	var out []string
	for _, s := range raw {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// rewriteRuleSetMatchers 把一条规则 matcher 里的 geoip / geosite 改写成 rule_set（名字「条件-值」），引用到的规则集记进 used
// （名字 → 规则集）。同一条规则里两类条件合进一个 rule_set，命中任一即算（节点端 rule_set 匹配器的语义）。
func rewriteRuleSetMatchers(matcher any, resolve ruleSetResolver, used map[string]RuleSetData) error {
	m, ok := matcher.(map[string]any)
	if !ok {
		return nil
	}
	var names []any
	for _, kind := range ruleSetKinds {
		v, ok := m[kind]
		if !ok {
			continue
		}
		delete(m, kind)
		for _, value := range ruleSetValues(v) {
			if resolve == nil {
				return fmt.Errorf("面板没有 %s 数据，不能用 %s 分流条件", kind, kind)
			}
			data, err := resolve(kind, value)
			if err != nil {
				return err
			}
			name := kind + "-" + value
			used[name] = data
			names = append(names, name)
		}
	}
	if names != nil {
		m["rule_set"] = names
	}
	return nil
}

// withRuleSets 把文档 routes 里的 geoip / geosite 条件改写成 rule_set 引用，写 rule_sets（名字 → 摘要）并重算摘要。
// 没有这两类条件的文档原样返回（文档与摘要不变）。
func withRuleSets(doc NodeConfigDoc, resolve ruleSetResolver) (NodeConfigDoc, error) {
	if !bytes.Contains(doc.JSON, []byte(`"geoip"`)) && !bytes.Contains(doc.JSON, []byte(`"geosite"`)) {
		return doc, nil
	}
	var m map[string]any
	if err := json.Unmarshal(doc.JSON, &m); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s 的配置文档不是 JSON 对象: %w", doc.NodeID, err)
	}
	routes, _ := m["routes"].([]any)
	used := map[string]RuleSetData{}
	for _, r := range routes {
		rule, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if err := rewriteRuleSetMatchers(rule["matcher"], resolve, used); err != nil {
			if errors.Is(err, errRuleSetPending) {
				return NodeConfigDoc{}, err
			}
			return NodeConfigDoc{}, fmt.Errorf("节点 %s：%w", doc.NodeID, err)
		}
	}
	if len(used) == 0 {
		return doc, nil
	}
	refs, list := docRuleSets(used)
	m["rule_sets"] = refs
	body, err := json.Marshal(m)
	if err != nil {
		return NodeConfigDoc{}, err
	}
	sum := sha256.Sum256(body)
	doc.JSON = body
	doc.SHA256 = hex.EncodeToString(sum[:])
	doc.RuleSets = list
	return doc, nil
}

// docRuleSets 把用到的规则集排成文档的 rule_sets（名字 → 摘要）与按摘要去重、排序的内容列表。
func docRuleSets(used map[string]RuleSetData) (map[string]any, []RuleSetData) {
	refs := make(map[string]any, len(used))
	var list []RuleSetData
	for name, d := range used {
		refs[name] = d.SHA256
		if !slices.ContainsFunc(list, func(x RuleSetData) bool { return x.SHA256 == d.SHA256 }) {
			list = append(list, d)
		}
	}
	slices.SortFunc(list, func(a, b RuleSetData) int { return strings.Compare(a.SHA256, b.SHA256) })
	return refs, list
}
