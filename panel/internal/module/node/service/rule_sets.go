package service

// 分流规则集：路由条件 geoip（国家/地区）与 geosite（域名分类）在配置文档里改写成 rule_set 引用，
// 规则集内容由会话按摘要补发（节点端只认 rule_sets_v1，见 .agents/rules/pdnd-node-panel-routing.md「分流规则集」）。
// 节点不带 geoip / geosite 库：geoip 的网段从外部城市库按国家在后台算好（pkg/geoip 的 CountrySets），private 是固定的内网与保留段；
// geosite 来自 v2fly 域名表（geosite.go）。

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

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
)

// FeatureRuleSets 是节点端能收规则集（RuleSets 消息、配置文档 rule_sets、rule_set 匹配器）的能力名，与 pdnd `panel/types.go` 同值。
const FeatureRuleSets = "rule_sets_v1"

// maxRuleSetBytes 是一份规则集内容的上限，与 pdnd route.MaxRuleSetBytes 同值：一条 RuleSets 消息只装一份，
// 要在通道单帧上限（4 MiB）内留出余量。超过的不下发，用到它的节点跳过并写原因。
const maxRuleSetBytes = 3 << 20

// geoIPPrivate 是 geoip 条件里表示内网与保留段的值。
const geoIPPrivate = "private"

// reasonRuleSetMissing 是节点端配置回执的原因码：配置引用的规则集节点本机没有（或本机那份坏了），面板据此重发。
const reasonRuleSetMissing = "rule_set_missing"

// nodeRuleSetsUnsupportedMsg 是服务器不支持规则集时给后台看的原因。
const nodeRuleSetsUnsupportedMsg = "这台服务器的节点端版本不支持「国家/地区」「域名分类」分流条件（要求服务器上所有在线机器都升级到支持规则集的版本）"

// errRuleSetPending：规则集要的数据还没备好（geoip 网段还在后台算、geosite 域名表还没下载），这一轮先不给这台服务器发配置。
// 不是配置错误：节点照旧跑现有配置，不停入站；数据备好后自动重算下发。
var errRuleSetPending = errors.New("暂缓下发")

// errRuleSetsUnsupported 是用了规则集条件、服务器又不支持 rule_sets_v1（withRuleSets 的能力门）。
var errRuleSetsUnsupported = errors.New(nodeRuleSetsUnsupportedMsg)

// RuleSetData 是一份规则集：内容（JSON，键见 pdnd route/ruleset.go）与其 SHA-256（小写 hex）。Content 被共享，只读。
type RuleSetData struct {
	SHA256  string
	Content []byte
}

// GeoIPSets 是按国家取网段的端口（pkg/geoip 的 CountrySets 实现）。可选：没装配（面板没配外部库）时
// 用了国家条件的节点跳过并写原因；装配了、城市库还没放上时 CountryPrefixes 报 geoip.ErrNoCityDB，同样跳过。
type GeoIPSets interface {
	// CountryPrefixes 返回国家（两位码）合并后的网段与库版本；ready=false 表示还在后台算，算好后调 OnReady 登记的回调；
	// err 非空表示这个国家还没有结果且后台遍历失败（会重试），这时节点跳过并写原因，不卡住整台服务器。
	CountryPrefixes(code string) (prefixes []netip.Prefix, version int64, ready bool, err error)
	OnReady(fn func())
}

// UseGeoIPSets 只在启动装配时调用（不并发安全）。算好一轮就让会话重算配置，补上这期间暂缓的节点。
func (s *Service) UseGeoIPSets(g GeoIPSets) {
	s.geoSets = g
	g.OnReady(func() {
		if s.sessions != nil {
			s.sessions.ConfigChanged()
		}
	})
}

// ruleSetCache 按（条件值, 数据版本）缓存编码好的规则集：同一版本只编码、摘要一次。零值可用。
type ruleSetCache struct {
	mu   sync.Mutex
	sets map[string]cachedRuleSet
}

type cachedRuleSet struct {
	version string
	data    RuleSetData
	err     error
}

// load 取缓存；没有或版本不同时调 build 编码并记下（错误同样缓存，同一版本数据不反复编码）。
func (c *ruleSetCache) load(key, version string, build func() (RuleSetData, error)) (RuleSetData, error) {
	c.mu.Lock()
	hit, ok := c.sets[key]
	c.mu.Unlock()
	if ok && hit.version == version {
		return hit.data, hit.err
	}
	data, err := build()
	c.mu.Lock()
	if c.sets == nil {
		c.sets = map[string]cachedRuleSet{}
	}
	c.sets[key] = cachedRuleSet{version: version, data: data, err: err}
	c.mu.Unlock()
	return data, err
}

// privateCIDRs 是 geoip private 的网段：内网、回环、链路本地、运营商级 NAT、基准测试、组播与保留段。
var privateCIDRs = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3",
	"::/127", "fc00::/7", "fe80::/10", "ff00::/8",
}

// encodeRuleSet 把规则集内容编成 JSON（空的键省略）并算摘要；超过上限报错。
func encodeRuleSet(label string, body any) (RuleSetData, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return RuleSetData{}, err
	}
	if len(b) > maxRuleSetBytes {
		return RuleSetData{}, fmt.Errorf("%s 展开后 %d 字节，超过单个规则集的上限 %d 字节，不能用作分流条件", label, len(b), maxRuleSetBytes)
	}
	sum := sha256.Sum256(b)
	return RuleSetData{SHA256: hex.EncodeToString(sum[:]), Content: b}, nil
}

type ipRuleSet struct {
	IPCIDR []string `json:"ip_cidr"`
}

type domainRuleSet struct {
	Domain        []string `json:"domain,omitempty"`
	DomainSuffix  []string `json:"domain_suffix,omitempty"`
	DomainKeyword []string `json:"domain_keyword,omitempty"`
}

// geoIPRuleSet 返回一个 geoip 值（小写国家码或 private）的规则集。还在后台算时返回 errRuleSetPending。
func (s *Service) geoIPRuleSet(code string) (RuleSetData, error) {
	if code == geoIPPrivate {
		return s.ruleSets.load("geoip:private", "fixed", func() (RuleSetData, error) {
			return encodeRuleSet("geoip private", ipRuleSet{IPCIDR: privateCIDRs})
		})
	}
	if s.geoSets == nil {
		return RuleSetData{}, geoip.ErrNoCityDB
	}
	prefixes, version, ready, err := s.geoSets.CountryPrefixes(code)
	if errors.Is(err, geoip.ErrNoCityDB) {
		return RuleSetData{}, err
	}
	if err != nil {
		return RuleSetData{}, fmt.Errorf("国家/地区网段计算失败（后台会重试）：%w", err)
	}
	if !ready {
		return RuleSetData{}, fmt.Errorf("%w：国家/地区网段还在计算，算好后自动下发", errRuleSetPending)
	}
	return s.ruleSets.load("geoip:"+code, strconv.FormatInt(version, 10), func() (RuleSetData, error) {
		if len(prefixes) == 0 {
			return RuleSetData{}, fmt.Errorf("城市库里没有国家/地区 %s 的网段", strings.ToUpper(code))
		}
		cidrs := make([]string, len(prefixes))
		for i, p := range prefixes {
			cidrs[i] = p.String()
		}
		return encodeRuleSet("geoip "+code, ipRuleSet{IPCIDR: cidrs})
	})
}

// ruleSetResolver 按条件（geoip / geosite）与值取规则集；serverConfigsWithSkips 经它改写这两类条件（测试换成桩）。
type ruleSetResolver func(kind, value string) (RuleSetData, error)

// ruleSetKinds 是改写成规则集的路由条件；规则集名是「条件-值」。
var ruleSetKinds = []string{"geoip", "geosite"}

// ruleSetResolverFor 返回一轮配置组装用的 ruleSetResolver：第一次遇到 geosite 条件时同步一次库里的域名表（syncGeoSite），
// 没用 geosite 的组装不多查库。
func (s *Service) ruleSetResolverFor(ctx context.Context) ruleSetResolver {
	var once, statusOnce sync.Once
	var lastErr string
	return func(kind, value string) (RuleSetData, error) {
		if kind != "geosite" {
			return s.geoIPRuleSet(value)
		}
		once.Do(func() { s.syncGeoSite(ctx) })
		d, err := s.geoSiteRuleSet(value)
		if errors.Is(err, errRuleSetPending) {
			// 暂缓要让人看得见卡在哪：带上最近一次下载失败的原因（ip_intel_status.last_error）
			statusOnce.Do(func() {
				if st, ok, e := s.repo.GetIPIntelStatus(ctx, geoSiteSource); e == nil && ok {
					lastErr = st.LastError
				}
			})
			if lastErr != "" {
				err = fmt.Errorf("%w；上次下载失败：%s", err, lastErr)
			}
		}
		return d, err
	}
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

// routesUseRuleSets 报告配置文档的 routes 里有没有规则带 geoip / geosite 条件。
func routesUseRuleSets(routes []any) bool {
	for _, r := range routes {
		rule, _ := r.(map[string]any)
		matcher, _ := rule["matcher"].(map[string]any)
		for _, kind := range ruleSetKinds {
			if _, ok := matcher[kind]; ok {
				return true
			}
		}
	}
	return false
}

// rewriteRuleSetMatcher 把一条规则 matcher 里的 geoip / geosite 改写成 rule_set（名字「条件-值」），引用到的规则集记进 used。
// 同一条规则里两类条件合进同一个 rule_set，命中任一即算（节点端 rule_set 匹配器的语义）；与其他条件仍是与。
func rewriteRuleSetMatcher(m map[string]any, resolve ruleSetResolver, used map[string]RuleSetData) error {
	var names []any
	for _, kind := range ruleSetKinds {
		v, ok := m[kind]
		if !ok {
			continue
		}
		delete(m, kind)
		for _, value := range ruleSetValues(v) {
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

// applyRuleSets 给一批服务器的文档改写 geoip / geosite 条件（serverConfigsWithSkips 在链式段之后调）。
// 能力门在改写之前、按原始 routes 判：用了这两类条件、服务器又不是全部在线机器都报 rule_sets_v1 的，跳过并写能力原因，
// 不去取数据（否则数据没备好时会先被记成暂缓，能力不足就看不出来了）。
// 其余改写失败的节点记进跳过集合：数据还没备好的记为暂缓（Hold），别的照常跳过并写原因。
func (s *Service) applyRuleSets(ctx context.Context, out map[uuid.UUID][]NodeConfigDoc, skips map[uuid.UUID]configSkip) {
	resolve := s.ruleSetResolverFor(ctx)
	for serverID, docs := range out {
		kept := docs[:0]
		supported := func() bool { return s.featureSupported(serverID, FeatureRuleSets) }
		for _, d := range docs {
			doc, err := withRuleSets(d, supported, resolve)
			if err != nil {
				skips[d.NodeID] = configSkip{ServerID: serverID, Reason: err.Error(), Hold: errors.Is(err, errRuleSetPending)}
				continue
			}
			kept = append(kept, doc)
		}
		out[serverID] = kept
	}
}

// withRuleSets 把文档 routes 里的 geoip / geosite 条件改写成 rule_set 引用，写 rule_sets（名字 → 摘要）并重算摘要。
// 没有这两类条件的文档原样返回（文档与摘要逐字节不变）；有而 supported 报否的返回 errRuleSetsUnsupported，不取数据。
func withRuleSets(doc NodeConfigDoc, supported func() bool, resolve ruleSetResolver) (NodeConfigDoc, error) {
	if !bytes.Contains(doc.JSON, []byte(`"geoip"`)) && !bytes.Contains(doc.JSON, []byte(`"geosite"`)) {
		return doc, nil
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(doc.JSON))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("配置文档不是 JSON 对象: %w", err)
	}
	routes, _ := m["routes"].([]any)
	if routesUseRuleSets(routes) && !supported() {
		return NodeConfigDoc{}, errRuleSetsUnsupported
	}
	used := map[string]RuleSetData{}
	for _, r := range routes {
		rule, _ := r.(map[string]any)
		matcher, _ := rule["matcher"].(map[string]any)
		if matcher == nil {
			continue
		}
		if err := rewriteRuleSetMatcher(matcher, resolve, used); err != nil {
			return NodeConfigDoc{}, err
		}
	}
	if len(used) == 0 {
		return doc, nil
	}
	// 入口注入的路由组规则（chain_route.go）先于这里改写好了，rule_sets 与 RuleSets 里已有它们的：并进去，不覆盖
	if prev, ok := m["rule_sets"].(map[string]any); ok {
		for name, sum := range prev {
			if _, dup := used[name]; !dup {
				if i := slices.IndexFunc(doc.RuleSets, func(x RuleSetData) bool { return x.SHA256 == sum }); i >= 0 {
					used[name] = doc.RuleSets[i]
				}
			}
		}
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

// docRuleSets 把用到的规则集翻成文档的 rule_sets（名字 → 摘要）与要随配置发的内容（按摘要去重、排序）。
func docRuleSets(used map[string]RuleSetData) (map[string]any, []RuleSetData) {
	refs := make(map[string]any, len(used))
	list := make([]RuleSetData, 0, len(used))
	for name, d := range used {
		refs[name] = d.SHA256
		if !slices.ContainsFunc(list, func(x RuleSetData) bool { return x.SHA256 == d.SHA256 }) {
			list = append(list, d)
		}
	}
	slices.SortFunc(list, func(a, b RuleSetData) int { return strings.Compare(a.SHA256, b.SHA256) })
	return refs, list
}

// validateRouting 是写路由（全局、组、节点私有）的校验：validateRoutingInput 之外，域名表已有数据时核对 geosite 分类存在，
// 免得拼错的分类名保存成功、组装配置时才让节点跳过。还没有数据时不拦（数据到了组装时再核，期间暂缓下发）。
func (s *Service) validateRouting(ctx context.Context, in *RoutingInput) (map[string]bool, error) {
	tags, err := validateRoutingInput(in)
	if err != nil {
		return nil, err
	}
	synced := false
	for i, r := range in.Routes {
		if !bytes.Contains(r.Matcher, []byte(`"geosite"`)) {
			continue
		}
		var m map[string]any
		if json.Unmarshal(r.Matcher, &m) != nil {
			continue
		}
		if !synced {
			s.syncGeoSite(ctx)
			synced = true
		}
		for _, v := range ruleSetValues(m["geosite"]) {
			if _, err := s.geoSiteRuleSet(v); err != nil && !errors.Is(err, errRuleSetPending) {
				return nil, errs.Invalid(map[string]string{"routes": fmt.Sprintf("第 %d 条规则：%v", i+1, err)})
			}
		}
	}
	return tags, nil
}
