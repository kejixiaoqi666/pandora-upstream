package service

// 防御总览（GET /v1/node-defense/overview）的读侧。

import (
	"context"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

const (
	// DefenseOverviewDefaultHours 是总览窗口（小时）的缺省；上限是小时汇总现在的保留天数（后台「数据保留」设置）。
	DefenseOverviewDefaultHours = 24
	// DefenseOverviewTopSources 是来源排行返回的条数；defenseOverviewRankPool 是参与排序的候选数：先按事件数取候选，
	// 再给候选逐个画像、按风险分排，免得给窗口内全部来源画像。
	DefenseOverviewTopSources = 50
	defenseOverviewRankPool   = 100
	// DefenseOverviewTopInbounds 是「按入站」小表的条数。
	DefenseOverviewTopInbounds = 20
	// defenseAttentionAutoWindow 是结论层数「自动建了几条规则」的回看窗口。
	defenseAttentionAutoWindow = 24 * time.Hour
)

// DefenseScenarioNames 是场景编号到名字的对照，与节点内核的 Scenario 名字和线格式 DefenseScenario 一一对应
// （grpc 包的 TestDefenseScenarioNamesMatchWire 钉住）。新场景只追加。
var DefenseScenarioNames = map[int]string{
	1: "reality_reject", 2: "tls_garbage", 3: "handshake_reset", 4: "slow_handshake", 5: "protocol_garbage",
	6: "auth_fail", 7: "replay_hit", 8: "fallback_abuse", 9: "multi_port", 10: "handshake_throttled",
	11: "syn_scan", 12: "scanner_fp",
}

// DefenseScenarioName 返回场景名；编号未知（节点比面板新）时返回 "scenario_<n>"。
func DefenseScenarioName(n int) string {
	if s, ok := DefenseScenarioNames[n]; ok {
		return s
	}
	return "scenario_" + strconv.Itoa(n)
}

// DefenseServerView 是总览里一台服务器的最近一份防御上报（与库里一行同形）；handler 经它取类型，不碰 repo。
type DefenseServerView = repo.DefenseServerRow

// DefenseOverviewView 是总览页要的读数。
type DefenseOverviewView struct {
	WindowHours int
	// MaxWindowHours 是窗口能选的上限：小时汇总现在的保留天数 × 24（后台「数据保留」的 defense_hourly_days）。
	MaxWindowHours int
	GeneratedAt    time.Time
	Totals         repo.DefenseTotalsRow
	Scenarios      []DefenseScenarioView
	Hours          []repo.DefenseHourRow
	// Sources 是陌生来源排行：按风险分降序（分数相同按事件数），最多 DefenseOverviewTopSources 条。
	Sources  []DefenseSourceView
	Inbounds []DefenseInboundView
	Servers  []DefenseServerView
	// Attention 是结论层：待处置事项与每台服务器的一句话结论。
	Attention DefenseAttention
	// Effective 是每台服务器的有效开关（全局与所在池覆盖取最保守的一档）。总览页的「期望」列用它，
	// 而不是全局那一份——否则有池覆盖的节点会被误判成「待应用」。读失败时为空，页面退回按全局显示。
	Effective map[uuid.UUID]repo.DefenseEffRow
	// Settings 是全局开关（没有覆盖的服务器就用它）。读失败时为零值，页面只靠 Effective。
	Settings DefenseSettings
	// Intel 是 IP 情报数据集的状态；读不到时为 nil。
	Intel *IPIntelStatusView
	// Lists 是前缀名单（Tor 出口、云厂商地址段）各自的状态；读失败为空。
	Lists []IPListStatusView
	// IntelFetchPaused 为真表示后台开关 security.ip_intel_fetch 关着：ASN 表与 Tor / 云名单不再下载，
	// 数据「很久没更新」是预期的，页面写「已暂停」而不是「过期」。读开关失败按没暂停显示。
	IntelFetchPaused bool
}

// DefenseScenarioView 是一个场景的合计。
type DefenseScenarioView struct {
	Code    int
	Name    string
	Events  int64
	Sources int64
}

// DefenseSourceRuleView 是来源此刻生效的最严规则：级别与到期时间。
type DefenseSourceRuleView struct {
	Level     int
	ExpiresAt time.Time
	Permanent bool
}

// DefenseSourceView 是来源排行里的一行。
type DefenseSourceView struct {
	Source      string
	Events      int64
	MaxLevel    int
	Scenarios   []string
	Servers     int64
	FirstSeen   time.Time
	LastSeen    time.Time
	ObserveOnly bool
	// Class 是来源的网络归类（ASN 表 + ip2region）；没有数据时是 unknown。
	Class ipintel.Class
	// Risk 是来源画像（评分 + 证据，仅建议）；读不到数据时为 nil。
	Risk *defprofile.Result
	// Rule 是此刻把它封着的规则（有多条取级别最高、到期最晚的）；没有为 nil。
	Rule *DefenseSourceRuleView
}

// DefenseInboundView 是「按入站」小表的一行：哪个节点被碰得最多、来自几个陌生来源、主要是什么场景。
type DefenseInboundView struct {
	Inbound     string
	NodeName    string
	Events      int64
	Sources     int64
	Strangers   int64
	Servers     int64
	TopScenario string
}

// DefenseOverview 读最近 hours 小时的防御总览；hours 非法（≤0 或超限）取缺省 / 上限。
func (s *Service) DefenseOverview(ctx context.Context, hours int) (DefenseOverviewView, error) {
	maxHours := s.defenseHourlyDays(ctx) * 24
	switch {
	case hours <= 0:
		hours = DefenseOverviewDefaultHours
	case hours > maxHours:
		hours = maxHours
	}
	now := s.clock().UTC()
	since := windowStart(now, hours)
	o, err := s.repo.DefenseOverviewSince(ctx, since, defenseOverviewRankPool, DefenseOverviewTopInbounds)
	if err != nil {
		return DefenseOverviewView{}, err
	}
	if o.Servers, err = s.withServerNames(ctx, o.Servers); err != nil {
		return DefenseOverviewView{}, err
	}
	if err := s.withNodeNames(ctx, o.Inbounds); err != nil {
		return DefenseOverviewView{}, err
	}
	v := DefenseOverviewView{WindowHours: hours, MaxWindowHours: maxHours, GeneratedAt: now, Totals: o.Totals, Hours: o.Hours, Servers: o.Servers}
	for _, sc := range o.Scenarios {
		v.Scenarios = append(v.Scenarios, DefenseScenarioView{
			Code: int(sc.Scenario), Name: DefenseScenarioName(int(sc.Scenario)), Events: sc.Events, Sources: sc.Sources,
		})
	}
	for _, in := range o.Inbounds {
		v.Inbounds = append(v.Inbounds, DefenseInboundView{
			Inbound: in.Inbound, NodeName: in.NodeName, Events: in.Events, Sources: in.Sources, Strangers: in.Strangers, Servers: in.Servers,
			TopScenario: DefenseScenarioName(int(in.TopScenario)),
		})
	}
	v.Sources, v.Attention.HighRiskOpen = s.rankDefenseSources(ctx, o.Sources, now)
	// 数据集状态读失败不拖垮总览：只是页面上看不到这一块。
	if st, err := s.nodes.DefenseIntelStatus(ctx); err == nil {
		v.Intel = &st
	}
	if ls, err := s.nodes.DefenseListStatus(ctx); err == nil {
		v.Lists = ls
	}
	if s.switches != nil {
		if on, err := s.switches.SwitchEnabled(ctx, settingssvc.SwitchSecurityIPIntelFetch); err == nil {
			v.IntelFetchPaused = !on
		}
	}
	// 全局开关与每台服务器的有效开关：读失败不拖垮总览（页面退回按全局显示）。
	if g, err := s.DefenseSettings(ctx); err == nil {
		v.Settings = g
	}
	if len(o.Servers) > 0 {
		ids := make([]uuid.UUID, 0, len(o.Servers))
		for _, sv := range o.Servers {
			ids = append(ids, sv.ServerID)
		}
		if eff, err := s.effectiveDefense(ctx, ids); err == nil {
			v.Effective = eff
		}
	}
	// 结论层：规则计数与激增判定读失败只是少那一条，不拖垮总览。
	in := attentionInput{Now: now, Servers: o.Servers, Effective: v.Effective, Global: v.Settings, HighRiskOpen: v.Attention.HighRiskOpen}
	hourStart := now.Truncate(time.Hour)
	if hrs, err := s.repo.DefenseHourlyTotals(ctx, hourStart.Add(-25*time.Hour), hourStart); err == nil {
		in.Hours = hrs
	}
	if rc, err := s.repo.DefenseRuleCounts(ctx, now, now.Add(-defenseAttentionAutoWindow)); err == nil {
		in.Rules = rc
	}
	// 当前规则包读失败时 Known 为假：断路器、拒收按不卡住处理，只是少那两类结论。
	if seq, at, ok, err := s.repo.DefenseBundleHead(ctx); err == nil {
		in.Bundle = bundleHead{Seq: seq, IssuedAt: at, Known: ok}
	}
	v.Attention = defenseAttention(in)
	return v, nil
}

// rankDefenseSources 给候选来源归类、画像、查生效规则，按风险分排序后取前 DefenseOverviewTopSources 条；
// 同时数出评分 ≥ high 且没有生效规则的个数（只在候选里数：候选之外的来源事件更少，画像也分不高）。
func (s *Service) rankDefenseSources(ctx context.Context, rows []repo.DefenseSourceRow, now time.Time) ([]DefenseSourceView, int) {
	if len(rows) == 0 {
		return nil, 0
	}
	views := make([]DefenseSourceView, 0, len(rows))
	raw := make([]string, 0, len(rows))
	for _, src := range rows {
		var names []string
		for _, f := range strings.Split(src.Scenarios, ",") {
			if n, err := strconv.Atoi(f); err == nil {
				names = append(names, DefenseScenarioName(n))
			}
		}
		row := DefenseSourceView{
			Source: src.Source, Events: src.Events, MaxLevel: int(src.MaxLevel), Scenarios: names, Servers: src.Servers,
			FirstSeen: src.FirstSeen.UTC(), LastSeen: src.LastSeen.UTC(), ObserveOnly: src.ObserveOnly,
			Class: ipintel.Class{Kind: ipintel.KindUnknown},
		}
		if ip, err := netip.ParseAddr(strings.TrimSuffix(src.Source, "/64")); err == nil {
			row.Class = s.classify(ctx, ip)
		}
		views = append(views, row)
		raw = append(raw, src.Source)
	}
	profiles := s.ProfileSources(ctx, raw)
	rules, err := s.repo.ActiveDefenseRulesForSources(ctx, raw, now)
	if err != nil {
		rules = nil
	}
	highOpen := 0
	for i := range views {
		if p, ok := profiles[views[i].Source]; ok {
			views[i].Risk = &p
		}
		for _, r := range rules[views[i].Source] {
			cur := views[i].Rule
			if cur == nil || int(r.Level) > cur.Level || (int(r.Level) == cur.Level && r.ExpiresAt.After(cur.ExpiresAt)) {
				views[i].Rule = &DefenseSourceRuleView{Level: int(r.Level), ExpiresAt: r.ExpiresAt.UTC(), Permanent: r.Permanent}
			}
		}
		if views[i].Rule == nil && views[i].Risk != nil && (views[i].Risk.Band == defprofile.BandHigh || views[i].Risk.Band == defprofile.BandSevere) {
			highOpen++
		}
	}
	score := func(v DefenseSourceView) int {
		if v.Risk == nil {
			return 0
		}
		return v.Risk.Score
	}
	sort.SliceStable(views, func(i, j int) bool {
		if a, b := score(views[i]), score(views[j]); a != b {
			return a > b
		}
		if views[i].Events != views[j].Events {
			return views[i].Events > views[j].Events
		}
		return views[i].Source < views[j].Source
	})
	if len(views) > DefenseOverviewTopSources {
		views = views[:DefenseOverviewTopSources]
	}
	return views, highOpen
}
