package service

// 外部情报灰名单（DEF-602；设计见 docs/node-defense/DESIGN.md §3、§9）。
//
// 两个来源：配置里的公开扫描器 / 滥用名单（沿用前缀名单的拉取、严格解析与缩水守卫），和 CrowdSec 本地 API 的拦截器决定流
// （pkg/crowdsec）。它们编成规则包里的 Grey 规则：命中的来源在节点上被放在 L2（降级）或 L3（拖延），只限制未认证连接，
// 认证成功过的来源免限，规则到期自然回落。**灰名单永远不丢弃连接**——级别只有 L2 / L3，这条上限在 crowdsec.Map、
// defrules 编码校验与节点执行三处各守一次。
//
// 策略键 greylist（迁移 00077）有 off / monitor / enforce 三档，缺省 off：旧版节点不认识 Grey 操作，会把整个规则包拒收，
// 所以要先把节点都升级，再开到 monitor（节点只数「本来会降级」）、最后 enforce。
// 编译时灰名单前缀同样要过豁免（自家服务器、人工豁免、最近认证成功的来源）：与它们重叠的整条剔掉。

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/crowdsec"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
	"github.com/aegispanel/nodeapi/defrules"
)

const (
	// PolicyGreylist 是灰名单策略的键。
	PolicyGreylist = "greylist"

	// 规则原因编号（接在 defense_rules_types.go 的后面，只追加）。
	RuleReasonGreyList    = 5 // 公开名单
	RuleReasonGreyBouncer = 6 // CrowdSec 拦截器

	greyRuleIDBase     uint64 = 2 << 40 // 灰名单规则的 id 从这里往上数，与显式规则（库自增）和策略规则（1<<40）都不相撞
	greyMaxRules              = 30000   // 单个包里灰名单规则条数上限；超过按级别与顺序截断（只会少降级，不会多处置）
	greyRuleTTL               = 12 * time.Hour
	greyV4Min                 = 16 // 灰名单前缀下限：IPv4 /16、IPv6 /32（与手工规则同一条线）
	greyV6Min                 = 32
	greyMaxLists              = 8
	crowdsecFullResync        = 6 * time.Hour
)

var greyNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,23}$`)

// GreylistList 是配置里的一个公开名单：纯文本，每行一个地址或 CIDR。Level 是命中后放在哪一级（2 降级 / 3 拖延）。
type GreylistList struct {
	Name  string
	URL   string
	Level int
}

// GreylistConfig 是灰名单的配置。CrowdSecURL 为空表示不接 CrowdSec。
type GreylistConfig struct {
	Lists       []GreylistList
	CrowdSecURL string
	CrowdSecKey string
}

// Validate 检查配置；名单地址必须是 https。
func (c GreylistConfig) Validate() error {
	if len(c.Lists) > greyMaxLists {
		return fmt.Errorf("灰名单名单最多 %d 个", greyMaxLists)
	}
	seen := map[string]bool{}
	for _, l := range c.Lists {
		if !greyNameRE.MatchString(l.Name) {
			return fmt.Errorf("灰名单名单名 %q 不合法：小写字母、数字、下划线，1～24 位，不以下划线开头", l.Name)
		}
		if seen[l.Name] {
			return fmt.Errorf("灰名单名单名 %q 重复", l.Name)
		}
		seen[l.Name] = true
		if l.Level != defrules.LevelDegrade && l.Level != defrules.LevelTarpit {
			return fmt.Errorf("灰名单名单 %s 的级别只能是 2 或 3，得 %d", l.Name, l.Level)
		}
		if !strings.HasPrefix(l.URL, "https://") || len(l.URL) > 512 || strings.ContainsAny(l.URL, " \t\r\n") {
			return fmt.Errorf("灰名单名单 %s 的地址必须是 https 且不含空白", l.Name)
		}
	}
	if (c.CrowdSecURL == "") != (c.CrowdSecKey == "") {
		return fmt.Errorf("CrowdSec 的地址与密钥必须同时配置")
	}
	return nil
}

// greylistRT 是灰名单的运行态，零值可用。
type greylistRT struct {
	mu        sync.Mutex
	client    *crowdsec.Client
	store     crowdsec.Store
	started   bool
	fullAt    time.Time
	lastOK    time.Time
	lastErr   string
	lastErrAt time.Time
}

// UseGreylist 校验灰名单配置并给 CrowdSec 建客户端（hc 为 nil 用允许内网的防 SSRF 客户端，因为 LAPI 通常就在本机或内网）。
// 公开名单由 node 的 UseGreyLists 并入前缀名单的刷新（app 用同一份配置装两边，先装这里校验）。配置不合法返回错误，已有设置不动。
func (s *Service) UseGreylist(cfg GreylistConfig, hc *http.Client) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	var client *crowdsec.Client
	if cfg.CrowdSecURL != "" {
		if hc == nil {
			hc = safehttp.Client(true)
		}
		c, err := crowdsec.New(cfg.CrowdSecURL, cfg.CrowdSecKey, hc)
		if err != nil {
			return err
		}
		client = c
	}
	s.grey.mu.Lock()
	s.grey.client, s.grey.started = client, false
	s.grey.mu.Unlock()
	return nil
}

// SyncCrowdSec 拉一次 CrowdSec 决定流并更新内存集合；返回集合是否有变化。没配置 CrowdSec 什么都不做。
// 第一次、出错之后、距上次全量超过 crowdsecFullResync 时用 startup=true 拿全量（出错后可能漏了增量，所以重来）。
// 失败只记状态不动已有集合：LAPI 暂时连不上不该让灰名单清空，条目自己带到期时间。
func (s *Service) SyncCrowdSec(ctx context.Context) (bool, error) {
	s.grey.mu.Lock()
	client := s.grey.client
	startup := !s.grey.started || s.clock().Sub(s.grey.fullAt) >= crowdsecFullResync
	s.grey.mu.Unlock()
	if client == nil {
		return false, nil
	}
	st, err := client.Stream(ctx, startup)
	now := s.clock().UTC()
	s.grey.mu.Lock()
	defer s.grey.mu.Unlock()
	if err != nil {
		s.grey.started = false
		s.grey.lastErr, s.grey.lastErrAt = strings.ToValidUTF8(err.Error(), ""), now
		return false, err
	}
	res := s.grey.store.Apply(st, startup, now)
	s.grey.started, s.grey.lastOK, s.grey.lastErr = true, now, ""
	if startup {
		s.grey.fullAt = now
	}
	return res.Added+res.Removed > 0 || startup, nil
}

// greyCand 是一条待编译的灰名单前缀。
type greyCand struct {
	prefix netip.Prefix
	level  uint8
	reason uint16
}

// greyCandidates 收集此刻的灰名单前缀：公开名单（按配置顺序）与 CrowdSec 决定。同一前缀留较高级别；前缀过宽的丢弃并计数；
// 总数超过 greyMaxRules 时按（级别高、先列的名单、前缀）截断。结果确定。
func (s *Service) greyCandidates(ctx context.Context, now time.Time) (out []greyCand, notes []string) {
	best := map[netip.Prefix]greyCand{}
	order := map[netip.Prefix]int{}
	seq := 0
	add := func(p netip.Prefix, level uint8, reason uint16) bool {
		a := p.Addr()
		if a.Is4() && p.Bits() < greyV4Min || a.Is6() && p.Bits() < greyV6Min {
			return false
		}
		if !a.IsGlobalUnicast() || a.IsPrivate() {
			return true // 内网与保留地址静默忽略，不算「过宽」
		}
		if old, ok := best[p]; !ok || level > old.level {
			best[p] = greyCand{p, level, reason}
		}
		if _, ok := order[p]; !ok {
			order[p] = seq
			seq++
		}
		return true
	}
	tooWide := 0
	for _, src := range s.nodes.DefenseGreyLists(ctx) {
		set := s.nodes.DefenseGreyListSet(ctx, src.Name)
		if set == nil {
			notes = append(notes, fmt.Sprintf("灰名单名单 %s 还没有可用数据", src.Short))
			continue
		}
		for _, p := range set.Prefixes() {
			if !add(p, src.Grey, RuleReasonGreyList) {
				tooWide++
			}
		}
	}
	if tooWide > 0 {
		notes = append(notes, fmt.Sprintf("灰名单名单里有 %d 条前缀比 IPv4 /%d、IPv6 /%d 更宽，已忽略", tooWide, greyV4Min, greyV6Min))
	}
	for _, g := range s.grey.store.Active(now) {
		add(g.Prefix, g.Level, RuleReasonGreyBouncer)
	}
	for _, c := range best {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.level != b.level {
			return a.level > b.level
		}
		if oa, ob := order[a.prefix], order[b.prefix]; oa != ob {
			return oa < ob
		}
		return a.prefix.Addr().Less(b.prefix.Addr()) || a.prefix.Addr() == b.prefix.Addr() && a.prefix.Bits() < b.prefix.Bits()
	})
	if len(out) > greyMaxRules {
		notes = append(notes, fmt.Sprintf("灰名单共 %d 条，超过单包上限 %d，已按级别与名单顺序截断", len(out), greyMaxRules))
		out = out[:greyMaxRules]
	}
	// 截断之后按前缀重排，规则 id 与内容不随名单内部顺序抖动
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].prefix, out[j].prefix
		if a.Addr() != b.Addr() {
			return a.Addr().Less(b.Addr())
		}
		return a.Bits() < b.Bits()
	})
	return out, notes
}

// compileGrey 把灰名单前缀编成 Grey 规则：先过豁免，再按策略模式决定是否只观察。读豁免失败整次编译放弃（与丢弃规则同一条原则）。
func (s *Service) compileGrey(ctx context.Context, in compileInputs, out *compiledBundle) error {
	if in.greyMode == DefenseModeOff || len(in.grey) == 0 {
		return nil
	}
	cands := make([]netip.Prefix, len(in.grey))
	for i, c := range in.grey {
		cands[i] = c.prefix
	}
	kept, dropped, err := s.FilterDenyPrefixes(ctx, cands)
	if err != nil {
		return fmt.Errorf("读豁免失败，放弃本次编译: %w", err)
	}
	if len(dropped) > 0 {
		out.skipped += len(dropped)
		out.notes = append(out.notes, fmt.Sprintf("灰名单前缀里有 %d 条与豁免重叠，已剔除", len(dropped)))
	}
	keptSet := make(map[netip.Prefix]bool, len(kept))
	for _, p := range kept {
		keptSet[p] = true
	}
	n := 0
	for _, c := range in.grey {
		if !keptSet[c.prefix] {
			continue
		}
		reason := c.reason
		if in.greyMode == DefenseModeMonitor {
			reason |= defrules.ReasonObserve
		}
		n++
		out.rules = append(out.rules, defrules.Rule{Op: defrules.Grey, Level: c.level, Prefix: c.prefix, TTL: greyRuleTTL, ID: greyRuleIDBase + uint64(n), Reason: reason}) //nolint:gosec // n 是计数，非负
	}
	out.grey = n
	out.notes = append(out.notes, fmt.Sprintf("灰名单策略 %s：下发 %d 条（只降级，不丢弃）", in.greyMode, n))
	return nil
}

// GreylistStatus 是后台展示用的灰名单状态。
type GreylistStatus struct {
	Policy DefensePolicy
	Lists  []IPListStatusView
	// CrowdSec
	CrowdSecConfigured bool
	CrowdSecEntries    int
	CrowdSecDropped    int
	CrowdSecSyncedAt   *time.Time
	CrowdSecLastError  string
}

// GreylistStatus 汇总灰名单策略、名单与 CrowdSec 的状态（不含任何密钥）。
func (s *Service) GreylistStatus(ctx context.Context) (GreylistStatus, error) {
	var out GreylistStatus
	var err error
	if out.Policy, err = s.DefensePolicy(ctx, PolicyGreylist); err != nil {
		return out, err
	}
	all, err := s.nodes.DefenseListStatus(ctx)
	if err != nil {
		return out, err
	}
	grey := map[string]bool{}
	for _, src := range s.nodes.DefenseGreyLists(ctx) {
		grey[src.Name] = true
	}
	for _, v := range all {
		if grey[v.Name] {
			out.Lists = append(out.Lists, v)
		}
	}
	s.grey.mu.Lock()
	defer s.grey.mu.Unlock()
	out.CrowdSecConfigured = s.grey.client != nil
	st := s.grey.store.Status()
	out.CrowdSecEntries, out.CrowdSecDropped = st.Entries, st.Dropped
	if !s.grey.lastOK.IsZero() {
		t := s.grey.lastOK
		out.CrowdSecSyncedAt = &t
	}
	out.CrowdSecLastError = s.grey.lastErr
	return out, nil
}

// UpdateDefensePolicyGreylist 改灰名单策略的模式，原因选填、写了进审计。灰名单只降级不封禁，所以切到 enforce 不需要误判回放闸门。
func (s *Service) UpdateDefensePolicyGreylist(ctx context.Context, mode, note string) (DefensePolicy, error) {
	return s.updateDefensePolicy(ctx, PolicyGreylist, mode, note, EnforceAck{})
}
