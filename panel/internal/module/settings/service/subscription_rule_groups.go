package service

// 订阅分流组（settings 键 subscription.rule_groups，用户 11-30 定，待拍板清单第 57 项）：每组是订阅里的一个手选策略组加一串规则，
// 命中规则的连接走这组里的节点。管理员可以开关、改组名、增删规则、改可用节点（排除哪些落地国家）、删组、加组。
//
// 缺行时是两组预置（Claude、Antigravity，内容与 11-30 之前写死在渲染器里的相同），都关着；不是新装的库（users 或 subscriptions 有行）
// 由迁移 00190 种成两组开着（在用的功能升级后不关）。预置组另有改不了的特殊规则（浏览器例外、通配等），由 subscription/render 按 preset 带出。
// 拉取侧经 subscription 的拉取快照读（30 秒兜底），保存提交后经 SubscriptionExtrasListener 立即失效。
//
// 预置内容与渲染器的 golden 一致：subscription/service 的 TestRuleGroupDefaultsMatchGolden 把这里的缺省开着渲染，与
// nodeapi/vectors/subscription/golden 的空节点样本逐字节比；迁移 00190 种的值由 TestRuleGroupsMigrationSeedMatchesDefaults 对照。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// keySubscriptionRuleGroups 是 []SubscriptionRuleGroup，缺省 DefaultSubscriptionRuleGroups()（两组预置、都关着）。
const keySubscriptionRuleGroups = "subscription.rule_groups"

// 分流组的上限。
const (
	MaxSubscriptionRuleGroups       = 20  // 组数
	MaxSubscriptionRuleGroupRules   = 500 // 每组规则条数
	MaxSubscriptionRuleGroupNameLen = 32  // 组名字数
	maxRuleGroupExcludeCountries    = 50
	maxRuleGroupRuleLen             = 300
)

// 预置组的标识，与 subscription/render 的 PresetClaude、PresetAntigravity 一致（subscription/service 的测试对照）。
const (
	RuleGroupPresetClaude      = "claude"
	RuleGroupPresetAntigravity = "antigravity"
)

// SubscriptionRuleTypes 是规则可用的类型（与 subscription/render 认的一致，subscription/service 的测试逐个渲染对照）。
var SubscriptionRuleTypes = []string{"DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD", "IP-CIDR", "IP-CIDR6", "IP-ASN"}

// SubscriptionRuleGroupReservedNames 是组名不能用的名字（不分大小写）：渲染器自己的组名与客户端内置策略名，
// 与 subscription/render 的 ReservedGroupNames 一致（subscription/service 的测试对照）。
var SubscriptionRuleGroupReservedNames = []string{
	"direct", "block", "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL",
	"节点选择", "自动选择", "故障转移", "流媒体", "专属协议",
}

// SubscriptionRuleGroup 是一个分流组。
type SubscriptionRuleGroup struct {
	// Preset 是预置组的标识（RuleGroupPreset*），自建的组为空；每种预置最多一组
	Preset  string `json:"preset"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Rules 是「类型,值」，规整后类型大写、域名小写、IP 段写成规范形式，去重保序；永不为 nil
	Rules []string `json:"rules"`
	// ExcludeCountries 是不进这组的落地国家代码（两位大写字母）；空表示全部节点都进；永不为 nil
	ExcludeCountries []string `json:"exclude_countries"`
}

// claudePresetRules 是预置 Claude 组的缺省规则：与 subscription/render 里 tools/clashrulesgen 生成的 claudeRuleData 相同
// （内置清单与上游 Claude 的并集）。上游重新生成后 golden 变了，TestRuleGroupDefaultsMatchGolden 会红，照着改这里。
var claudePresetRules = []string{
	"DOMAIN-SUFFIX,anthropic.com",
	"DOMAIN-SUFFIX,claude.ai",
	"DOMAIN-SUFFIX,claude.com",
	"DOMAIN-SUFFIX,claudeusercontent.com",
	"DOMAIN-SUFFIX,clau.de",
	"DOMAIN-SUFFIX,modelcontextprotocol.io",
	"DOMAIN-SUFFIX,claudemcpclient.com",
	"DOMAIN-SUFFIX,claudemcpcontent.com",
	"DOMAIN,anthropic.auth0.com",
	"DOMAIN,anthropic-com.ghost.io",
	"DOMAIN,servd-anthropic-website.b-cdn.net",
	"DOMAIN,anthropic.com.cdn.cloudflare.net",
	"DOMAIN,cdn.usefathom.com",
	"DOMAIN,cdn.growthbook.io",
	"DOMAIN-SUFFIX,statsigapi.net",
	"DOMAIN,browser-intake-us5-datadoghq.com",
	"DOMAIN,http-intake.logs.us5.datadoghq.com",
	"IP-CIDR,160.79.104.0/21",
	"IP-CIDR6,2607:6bc0::/32",
	"IP-ASN,399358",
	"DOMAIN-SUFFIX,withpersona.com",
	"DOMAIN-SUFFIX,frompersona.com",
	"DOMAIN,maps.googleapis.com",
	"DOMAIN,claude.googleapis.com",
}

// antigravityPresetRules 是预置 Antigravity 组的缺省规则。
var antigravityPresetRules = []string{
	"DOMAIN-KEYWORD,antigravity",
	"DOMAIN,cloudcode-pa.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.googleapis.com",
	"DOMAIN,aicode.googleapis.com",
	"DOMAIN,cloudaicompanion.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.sandbox.googleapis.com",
	"DOMAIN,autopush-cloudcode-pa.sandbox.googleapis.com",
}

// DefaultSubscriptionRuleGroups 是缺行时的值：两组预置，排除香港出口，都关着（新装缺省关，用户 11-30 定）。每次返回新切片。
func DefaultSubscriptionRuleGroups() []SubscriptionRuleGroup {
	return []SubscriptionRuleGroup{
		{Preset: RuleGroupPresetClaude, Name: "Claude", Rules: slices.Clone(claudePresetRules), ExcludeCountries: []string{"HK"}},
		{Preset: RuleGroupPresetAntigravity, Name: "Antigravity", Rules: slices.Clone(antigravityPresetRules), ExcludeCountries: []string{"HK"}},
	}
}

// SubscriptionRuleGroups 读分流组；缺行回 DefaultSubscriptionRuleGroups()。库里的值解不开按内部错误返回
// （后台页面与拉取快照都是低频读，拉取快照重读失败时沿用旧快照，见 subscription/service/pull_extras.go）。
func (s *Service) SubscriptionRuleGroups(ctx context.Context) ([]SubscriptionRuleGroup, error) {
	vals, err := s.store.Values(ctx, []string{keySubscriptionRuleGroups})
	if err != nil {
		return nil, err
	}
	return decodeRuleGroups(vals)
}

func decodeRuleGroups(vals map[string]json.RawMessage) ([]SubscriptionRuleGroup, error) {
	if raw, ok := vals[keySubscriptionRuleGroups]; !ok || len(raw) == 0 {
		return DefaultSubscriptionRuleGroups(), nil
	}
	groups, err := decodeOr(vals, keySubscriptionRuleGroups, []SubscriptionRuleGroup{})
	if err != nil {
		return nil, err
	}
	if groups == nil {
		groups = []SubscriptionRuleGroup{}
	}
	for i := range groups {
		if groups[i].Rules == nil {
			groups[i].Rules = []string{}
		}
		if groups[i].ExcludeCountries == nil {
			groups[i].ExcludeCountries = []string{}
		}
	}
	return groups, nil
}

// SetSubscriptionRuleGroups 整份替换分流组：先规整校验，再在锁住这一行的事务里与旧值比较，有变化才写、写审计、提交后清拉取快照。
func (s *Service) SetSubscriptionRuleGroups(ctx context.Context, in []SubscriptionRuleGroup) error {
	groups, err := normalizeRuleGroups(in)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, []string{keySubscriptionRuleGroups})
		if err != nil {
			return err
		}
		old, err := decodeRuleGroups(vals)
		if err != nil {
			return err
		}
		_, stored := vals[keySubscriptionRuleGroups]
		// 没有行时与缺省值相同也算没变：不写行，免得以后改缺省值时这一行把旧缺省钉住
		if ruleGroupsDigest(old) == ruleGroupsDigest(groups) {
			return nil
		}
		if err := s.writeChanges(ctx, []change{{key: keySubscriptionRuleGroups, value: groups}}); err != nil {
			return err
		}
		// 整份规则可能有上万字，审计只记条数、开着的组名与整份的摘要（同 subscription.host_rewrites 的做法），不写整份
		before := ruleGroupsAudit(old)
		before[keySubscriptionRuleGroups+"_stored"] = stored
		if err := s.writeAudit(ctx, auditSubscriptionExtrasChanged, auditResourceSettings, map[string]any{
			"group":  "subscription",
			"before": before,
			"after":  ruleGroupsAudit(groups),
		}); err != nil {
			return err
		}
		s.subscriptionExtrasChanged(ctx)
		return nil
	})
}

// ruleGroupsDigest 是整份分流组的 JSON 的 SHA-256（小写 hex），比较与审计都用它。
func ruleGroupsDigest(gs []SubscriptionRuleGroup) string {
	b, _ := json.Marshal(gs) // 只有字符串、布尔与字符串切片，不会失败
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ruleGroupsAudit(gs []SubscriptionRuleGroup) map[string]any {
	enabled := []string{}
	rules := 0
	for _, g := range gs {
		if g.Enabled {
			enabled = append(enabled, g.Name)
		}
		rules += len(g.Rules)
	}
	return map[string]any{
		keySubscriptionRuleGroups + "_count":       len(gs),
		keySubscriptionRuleGroups + "_enabled":     enabled,
		keySubscriptionRuleGroups + "_rules_count": rules,
		keySubscriptionRuleGroups + "_sha256":      ruleGroupsDigest(gs),
	}
}

// ruleGroupDomainRe 是 DOMAIN、DOMAIN-SUFFIX 的值：小写字母、数字、连字符与下划线组成的一段或多段（后缀可以只有一段，如 cn）。
var ruleGroupDomainRe = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*$`)

// ruleGroupKeywordRe 是 DOMAIN-KEYWORD 的值。
var ruleGroupKeywordRe = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// ruleGroupNameRe 是组名：字母开头，字母、数字、空格、- _ . & 组成（& 用于「Antigravity & Google」这类合并组名）。逗号、等号、引号、括号、冒号、# 等会破坏
// Clash 的 YAML 流式写法与 Surge、Surfboard 的一行写法（组名原样写进去，不加引号），一律不收。& 只在开头才是 YAML 锚点，
// 字母开头保证它不会出现在开头；Surge、Surfboard、sing-box 里它没有特殊含义。
var ruleGroupNameRe = regexp.MustCompile(`^\p{L}[\p{L}\p{N} _.&-]*$`)

// yamlKeywords 是 YAML 会当成布尔或空值的写法：组名在 Clash 里不加引号，叫这些名字会变成别的类型。
var yamlKeywords = []string{"true", "false", "yes", "no", "on", "off", "null", "y", "n"}

// normalizeRuleGroups 校验整份分流组并规整；fields 的键是 rule_groups.<序号>.<字段>（序号从 0 起）。
func normalizeRuleGroups(in []SubscriptionRuleGroup) ([]SubscriptionRuleGroup, error) {
	if len(in) > MaxSubscriptionRuleGroups {
		return nil, errs.Invalid(map[string]string{"rule_groups": "分流组最多 " + strconv.Itoa(MaxSubscriptionRuleGroups) + " 组"})
	}
	out := make([]SubscriptionRuleGroup, 0, len(in))
	presets := map[string]bool{}
	names := map[string]bool{}
	for i, g := range in {
		field := func(name string) string { return "rule_groups." + strconv.Itoa(i) + "." + name }
		switch g.Preset {
		case "":
		case RuleGroupPresetClaude, RuleGroupPresetAntigravity:
			if presets[g.Preset] {
				return nil, errs.Invalid(map[string]string{field("preset"): "同一个预置组只能有一组"})
			}
			presets[g.Preset] = true
		default:
			return nil, errs.Invalid(map[string]string{field("preset"): "不认识的预置组"})
		}
		name, msg := normalizeRuleGroupName(g.Name)
		if msg == "" && names[strings.ToLower(name)] {
			msg = "组名重复：" + name
		}
		if msg != "" {
			return nil, errs.Invalid(map[string]string{field("name"): msg})
		}
		names[strings.ToLower(name)] = true
		rules, msg := normalizeRuleGroupRules(g.Rules)
		if msg != "" {
			return nil, errs.Invalid(map[string]string{field("rules"): msg})
		}
		countries, msg := normalizeRuleGroupCountries(g.ExcludeCountries)
		if msg != "" {
			return nil, errs.Invalid(map[string]string{field("exclude_countries"): msg})
		}
		out = append(out, SubscriptionRuleGroup{Preset: g.Preset, Name: name, Enabled: g.Enabled, Rules: rules, ExcludeCountries: countries})
	}
	return out, nil
}

func normalizeRuleGroupName(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	switch {
	case name == "":
		return "", "组名必填"
	case utf8.RuneCountInString(name) > MaxSubscriptionRuleGroupNameLen:
		return "", "组名最多 " + strconv.Itoa(MaxSubscriptionRuleGroupNameLen) + " 个字"
	case hasControl(name):
		return "", "组名不能包含换行或控制字符"
	case !ruleGroupNameRe.MatchString(name) || slices.Contains(yamlKeywords, strings.ToLower(name)):
		return "", "组名要以文字开头，只用文字、数字、空格和 - _ . &，不能是 true、no、null 这类词"
	case slices.ContainsFunc(SubscriptionRuleGroupReservedNames, func(r string) bool { return strings.EqualFold(r, name) }):
		return "", "「" + name + "」是订阅里已有的组名或客户端内置策略，换一个"
	}
	return name, ""
}

// normalizeRuleGroupRules 规整规则：去首尾空白、跳过空行，类型大写，值按类型校验并写成规范形式，完全相同的去重保序。
func normalizeRuleGroupRules(in []string) ([]string, string) {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > maxRuleGroupRuleLen || strings.ContainsFunc(line, unicode.IsControl) {
			return nil, "规则太长或含控制字符：" + truncateRunes(line, 40)
		}
		kind, value, ok := strings.Cut(line, ",")
		kind = strings.ToUpper(strings.TrimSpace(kind))
		value = strings.TrimSpace(value)
		if !ok || !slices.Contains(SubscriptionRuleTypes, kind) {
			return nil, "规则要写成「类型,值」，类型只能是 " + strings.Join(SubscriptionRuleTypes, "、") + "：" + truncateRunes(line, 40)
		}
		norm, good := normalizeRuleValue(kind, value)
		if !good {
			return nil, kind + " 的值不对：" + truncateRunes(line, 40)
		}
		rule := kind + "," + norm
		if seen[rule] {
			continue
		}
		seen[rule] = true
		out = append(out, rule)
	}
	if len(out) > MaxSubscriptionRuleGroupRules {
		return nil, "每组最多 " + strconv.Itoa(MaxSubscriptionRuleGroupRules) + " 条规则"
	}
	return out, ""
}

func normalizeRuleValue(kind, value string) (string, bool) {
	switch kind {
	case "DOMAIN", "DOMAIN-SUFFIX":
		v := strings.ToLower(value)
		return v, len(v) <= 253 && ruleGroupDomainRe.MatchString(v)
	case "DOMAIN-KEYWORD":
		v := strings.ToLower(value)
		return v, ruleGroupKeywordRe.MatchString(v)
	case "IP-CIDR", "IP-CIDR6":
		p, err := netip.ParsePrefix(value)
		if err != nil || p != p.Masked() || p.Addr().Zone() != "" || p.Addr().Is4() != (kind == "IP-CIDR") || p.Addr().Is4In6() {
			return "", false
		}
		return p.String(), true
	case "IP-ASN":
		n, err := strconv.ParseUint(value, 10, 32)
		return strconv.FormatUint(n, 10), err == nil && n > 0 && value == strconv.FormatUint(n, 10)
	}
	return "", false
}

// normalizeRuleGroupCountries 规整排除的落地国家：两位字母转大写，去重保序。
func normalizeRuleGroupCountries(in []string) ([]string, string) {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		cc := strings.ToUpper(strings.TrimSpace(raw))
		if len(cc) != 2 || cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
			return nil, "国家代码是两位字母，如 HK：" + truncateRunes(raw, 10)
		}
		if !slices.Contains(out, cc) {
			out = append(out, cc)
		}
	}
	if len(out) > maxRuleGroupExcludeCountries {
		return nil, "排除的国家最多 " + strconv.Itoa(maxRuleGroupExcludeCountries) + " 个"
	}
	return out, ""
}

// truncateRunes 截到 n 个字符（提示里引用原文，免得一整行几百字塞进错误里）。
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
