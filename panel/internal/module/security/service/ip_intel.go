package service

// 后台「IP 情报」页（安全 › IP 情报）：谁被封、为什么封、封多久、封几次、做了什么。
// 只读，不新增表：封禁来自 node_defense_rules（每次封禁一行，永久保留），「做了什么」来自 node_defense_hourly 的小时汇总。
// 归属单位先取纯真库，没有再用外部库补漏（见 OwnerSourceLookup）；来源网络性质沿用 IPClassifier，只展示、不参与判定。
// 国内机房策略展开的网段不是具体来源，不进档案表，只在汇总里单列一项。

import (
	"context"
	"encoding/json"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	ipIntelRuleLimit   = 20000 // 趋势与分布最多读这么多条规则
	ipIntelSourceLimit = 5000  // 档案表最多按这么多个前缀合并（最近被封的在前）
	ipIntelSourceDays  = 90    // 档案表回看多少天内被封过的来源（仍在途的不受限）
	ipIntelPageMax     = 100
	ipIntelPageDefault = 20
)

// ipIntelLoc 是「一天」的口径：北京时间，和每日拉取、节点使用日表一致。
var ipIntelLoc = time.FixedZone("CST", 8*3600)

// 封禁原因的归类键（前端有同名的中文）。规则表自己的原因码只有手工、评分、策略、重犯四种，
// 细分看证据：自动规则带的证据按得分从高到低排，取第一条非「总分」的证据码归类。
const (
	IPIntelCatManual     = "manual"     // 管理员手工
	IPIntelCatScan       = "scan"       // 扫描器指纹、端口扫描、多端口
	IPIntelCatProbe      = "probe"      // 协议探测：握手异常、REALITY 非 TLS、回落滥用
	IPIntelCatAuth       = "auth"       // 认证攻击：认证失败、换着凭据试
	IPIntelCatDatacenter = "datacenter" // 机房网络（网络性质给的分最高）
	IPIntelCatPersistent = "persistent" // 高频持续、多服务器扩散
	IPIntelCatOther      = "other"
)

var ipIntelEvidenceCat = map[string]string{
	"scanner_fp": IPIntelCatScan, "net_scanner": IPIntelCatScan, "syn_scan": IPIntelCatScan, "multi_port": IPIntelCatScan,
	"port_fixed": IPIntelCatScan, "port_sequential": IPIntelCatScan,
	"probe_traffic": IPIntelCatProbe, "reality_not_tls": IPIntelCatProbe, "reality_sni": IPIntelCatProbe, "fallback_abuse": IPIntelCatProbe,
	"auth_attack": IPIntelCatAuth, "cred_rotate": IPIntelCatAuth,
	"net_domestic_datacenter": IPIntelCatDatacenter, "net_overseas_datacenter": IPIntelCatDatacenter,
	"rate_peak": IPIntelCatPersistent, "sustained": IPIntelCatPersistent, "recurring": IPIntelCatPersistent, "round_the_clock": IPIntelCatPersistent,
	"scenario_variety": IPIntelCatPersistent, "server_spread": IPIntelCatPersistent, "inbound_spread": IPIntelCatPersistent, "node_escalated": IPIntelCatPersistent,
}

// ipIntelCategory 给一条规则归类：手工的就是手工；自动的看第一条有得分、非「总分」的证据。
func ipIntelCategory(origin, evidenceJSON string) string {
	if origin == RuleOriginManual {
		return IPIntelCatManual
	}
	var ev []RuleEvidence
	if json.Unmarshal([]byte(evidenceJSON), &ev) != nil {
		return IPIntelCatOther
	}
	for _, e := range ev {
		if e.Code == "score" || e.Points <= 0 {
			continue
		}
		if c, ok := ipIntelEvidenceCat[e.Code]; ok {
			return c
		}
		return IPIntelCatOther
	}
	return IPIntelCatOther
}

// 封禁时长分布的分档键（按规则设定的有效期）。
const (
	IPIntelDurShort = "lt_1h"  // 不到 1 小时
	IPIntelDurHours = "lt_24h" // 1 小时到不满 1 天
	IPIntelDurDays  = "lt_7d"  // 1 天到不满 7 天
	IPIntelDurWeeks = "ge_7d"  // 7 天及以上
)

func ipIntelDurBucket(ttlSeconds int32) string {
	switch {
	case ttlSeconds < 3600:
		return IPIntelDurShort
	case ttlSeconds < 86400:
		return IPIntelDurHours
	case ttlSeconds < 7*86400:
		return IPIntelDurDays
	default:
		return IPIntelDurWeeks
	}
}

// OwnerSourceLookup 是 OwnerLookup 的可选扩展：除了归属单位文本，还说明它来自哪一路（"qqwry" 纯真 / "fallback" 补漏库）。
// 没实现它就只有文本，来源标为空。
type OwnerSourceLookup interface {
	LookupWithSource(addr netip.Addr) (org, from string)
}

// 归属单位的来源标记。
const (
	OwnerFromQQWry    = "qqwry"
	OwnerFromFallback = "fallback"
)

func (s *Service) ipIntelNow() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func ipIntelDayStart(t time.Time) time.Time {
	l := t.In(ipIntelLoc)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, ipIntelLoc).UTC()
}

// IPIntelBucket 是一个分类键加次数。
type IPIntelBucket struct {
	Key string
	N   int64
}

// IPIntelDay 是一天里各原因归类新增的封禁数。
type IPIntelDay struct {
	Day   string
	Total int64
	ByCat map[string]int64
}

// IPIntelCards 是关键数。
type IPIntelCards struct {
	Active         int64
	NewToday       int64
	NewYesterday   int64
	Repeat         int64
	Dropped        int64 // 各节点按面板规则实际丢弃的连接数（自节点开机起累计，不分窗口）
	WouldDrop      int64 // monitor 档位下「本来会丢」的连接数（同样是累计）
	LongestSeconds int64
	Pending        int64
}

// IPIntelPolicyView 是国内机房策略的现状：它展开的网段不算具体来源。
type IPIntelPolicyView struct {
	Mode     string
	Prefixes int64
}

// IPIntelSummaryView 是页面上半部（关键数与四张图）的数据。
type IPIntelSummaryView struct {
	GeneratedAt time.Time
	Days        int
	Cards       IPIntelCards
	Trend       []IPIntelDay
	Categories  []IPIntelBucket // 原因占比（按窗口内新建的规则数）
	Durations   []IPIntelBucket // 封禁时长分布（设定时长，只算生效过的）
	Kinds       []IPIntelBucket // 来源类型（档案表里的来源按网络性质数）
	Policy      IPIntelPolicyView
	Truncated   bool // 规则多到读不完（取最近的），趋势与分布偏少
}

// IPIntelSummary 读页面上半部：关键数、趋势、原因、时长、来源类型。days 取 7 或 30。
func (s *Service) IPIntelSummary(ctx context.Context, days int) (IPIntelSummaryView, error) {
	if days != 7 && days != 30 {
		return IPIntelSummaryView{}, errs.Invalid(map[string]string{"days": "只能是 7 或 30"})
	}
	now := s.ipIntelNow()
	today := ipIntelDayStart(now)
	since := today.AddDate(0, 0, -(days - 1))
	out := IPIntelSummaryView{GeneratedAt: now, Days: days}

	counts, err := s.repo.IPIntelCountsAt(ctx, now, since, today)
	if err != nil {
		return out, err
	}
	dropped, would, err := s.repo.IPIntelRuleDrops(ctx)
	if err != nil {
		return out, err
	}
	out.Cards = IPIntelCards{Active: counts.Active, NewToday: counts.NewSince, NewYesterday: counts.NewPrev, Repeat: counts.Repeat,
		Dropped: dropped, WouldDrop: would, LongestSeconds: counts.LongestSeconds, Pending: counts.Pending}

	rows, err := s.repo.IPIntelRules(ctx, since, ipIntelRuleLimit)
	if err != nil {
		return out, err
	}
	out.Truncated = len(rows) >= ipIntelRuleLimit
	trend := make(map[string]*IPIntelDay, days)
	order := make([]string, 0, days)
	for i := 0; i < days; i++ {
		d := since.In(ipIntelLoc).AddDate(0, 0, i).Format("2006-01-02")
		trend[d] = &IPIntelDay{Day: d, ByCat: map[string]int64{}}
		order = append(order, d)
	}
	cats, durs := map[string]int64{}, map[string]int64{}
	for _, r := range rows {
		if r.CreatedAt.Before(since) {
			continue // 只是因为仍在途才读进来的老规则，不算窗口内新增
		}
		cat := ipIntelCategory(r.Origin, r.Evidence)
		cats[cat]++
		if d := trend[r.CreatedAt.In(ipIntelLoc).Format("2006-01-02")]; d != nil {
			d.Total++
			d.ByCat[cat]++
		}
		if r.ActivatedAt != nil {
			durs[ipIntelDurBucket(r.TTLSeconds)]++
		}
	}
	for _, d := range order {
		out.Trend = append(out.Trend, *trend[d])
	}
	out.Categories = ipIntelBuckets(cats, []string{IPIntelCatScan, IPIntelCatProbe, IPIntelCatAuth, IPIntelCatDatacenter, IPIntelCatPersistent, IPIntelCatManual, IPIntelCatOther})
	out.Durations = ipIntelBuckets(durs, []string{IPIntelDurShort, IPIntelDurHours, IPIntelDurDays, IPIntelDurWeeks})

	base, err := s.ipIntelBase(ctx, now)
	if err != nil {
		return out, err
	}
	kinds := map[string]int64{}
	for _, b := range base {
		kinds[b.net.Kind]++
	}
	out.Kinds = ipIntelBuckets(kinds, []string{"datacenter", "scanner", "tor", "isp", "mobile", "education", "private", "unknown"})

	mode, prefixes, err := s.repo.IPIntelPolicy(ctx)
	if err != nil {
		return out, err
	}
	out.Policy = IPIntelPolicyView{Mode: mode, Prefixes: prefixes}
	return out, nil
}

// ipIntelBuckets 按给定的键顺序出桶，没有的键补 0，顺序固定，页面不会因为数据变化而换位。
func ipIntelBuckets(m map[string]int64, keys []string) []IPIntelBucket {
	out := make([]IPIntelBucket, 0, len(keys))
	seen := map[string]bool{}
	for _, k := range keys {
		out = append(out, IPIntelBucket{Key: k, N: m[k]})
		seen[k] = true
	}
	extra := make([]string, 0)
	for k := range m {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		out = append(out, IPIntelBucket{Key: k, N: m[k]})
	}
	return out
}

// ipIntelSrc 是合并后的一个来源前缀，带网络性质与归属单位。
type ipIntelSrc struct {
	row       repo.IPIntelSourceRow
	prefix    netip.Prefix
	net       NetInfo
	owner     string
	ownerFrom string
	status    string
	category  string
	repeat    bool
}

// 档案状态。
const (
	IPIntelStatusLive    = "live"
	IPIntelStatusPending = "pending"
	IPIntelStatusExpired = "expired"
	IPIntelStatusRevoked = "revoked"
)

func (s *Service) ipIntelBase(ctx context.Context, now time.Time) ([]ipIntelSrc, error) {
	since := now.AddDate(0, 0, -ipIntelSourceDays)
	rows, err := s.repo.IPIntelSources(ctx, now, since, ipIntelSourceLimit)
	if err != nil {
		return nil, err
	}
	out := make([]ipIntelSrc, 0, len(rows))
	for _, r := range rows {
		p, err := netip.ParsePrefix(r.Prefix)
		if err != nil {
			continue
		}
		b := ipIntelSrc{row: r, prefix: p, category: ipIntelCategory(r.LastOrigin, r.LastEvidence), repeat: r.Bans >= 2 || r.MaxStrikes >= 2}
		switch {
		case r.Live:
			b.status = IPIntelStatusLive
		case r.Pending:
			b.status = IPIntelStatusPending
		case r.LastStatus == RuleStatusRevoked:
			b.status = IPIntelStatusRevoked
		default:
			b.status = IPIntelStatusExpired
		}
		addr := p.Addr()
		if s.class != nil {
			b.net = netInfo(s.class.ClassifySource(ctx, addr))
		}
		if b.net.Kind == "" {
			b.net.Kind = "unknown"
		}
		b.owner, b.ownerFrom = s.ipIntelOwner(addr)
		out = append(out, b)
	}
	return out, nil
}

// ipIntelOwner 先取纯真库的归属单位，没有再用补漏库；返回文本与来源标记。
func (s *Service) ipIntelOwner(addr netip.Addr) (string, string) {
	if s.owner == nil {
		return "", ""
	}
	if o, ok := s.owner.(OwnerSourceLookup); ok {
		return o.LookupWithSource(addr)
	}
	return s.owner.Lookup(addr), ""
}

// IPIntelFilter 是档案表的过滤、排序与分页。空串表示不限。
type IPIntelFilter struct {
	Status   string // live / pending / ended（到期或撤销）/ repeat（重复被封）
	Kind     string // 网络性质
	Category string // 最近一次封禁的原因归类
	Q        string // 地址、归属单位、AS 名或 AS 号的片段
	Sort     string // recent（缺省）/ bans / duration
	Limit    int
	Offset   int
}

// IPIntelAction 是「做了什么」里的一个场景与次数。
type IPIntelAction struct {
	Scenario string
	Events   int64
}

// IPIntelSourceView 是档案表的一行。
type IPIntelSourceView struct {
	Prefix     string
	Net        NetInfo
	Owner      string
	OwnerFrom  string
	Status     string
	LiveUntil  *time.Time
	Category   string
	Origin     string
	Bans       int64
	MaxStrikes int32
	SetSeconds int64
	EffSeconds int64
	FirstBan   time.Time
	LastBan    time.Time
	Actions    []IPIntelAction // 事件最多的前几个场景（自 SourceDays 起）
	Events     int64           // 这些来源在回看窗口里的事件总数
	LastSeen   *time.Time
	Servers    int64
	Daily      []int64 // 近 30 天每天的事件数（最老的在前，北京时间分天）
}

// IPIntelTabCounts 是档案表各状态页签上的数，按其余过滤（类型、原因、搜索）算，不受状态过滤影响。
type IPIntelTabCounts struct {
	All, Live, Repeat, Pending, Ended int64
}

// IPIntelSourcesView 是档案表一页。
type IPIntelSourcesView struct {
	Total     int64
	Counts    IPIntelTabCounts
	Sources   []IPIntelSourceView
	Truncated bool // 来源多到只按最近被封的前 ipIntelSourceLimit 个合并
}

// IPIntelSources 读档案表一页。先在内存里过滤、排序、数页签（来源数有上限），再只对这一页补「做了什么」与每日小柱。
func (s *Service) IPIntelSources(ctx context.Context, f IPIntelFilter) (IPIntelSourcesView, error) {
	if f.Limit <= 0 {
		f.Limit = ipIntelPageDefault
	}
	if f.Limit > ipIntelPageMax {
		f.Limit = ipIntelPageMax
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	switch f.Status {
	case "", IPIntelStatusLive, IPIntelStatusPending, "ended", "repeat":
	default:
		return IPIntelSourcesView{}, errs.Invalid(map[string]string{"status": "不是有效的状态"})
	}
	switch f.Sort {
	case "", "recent", "bans", "duration":
	default:
		return IPIntelSourcesView{}, errs.Invalid(map[string]string{"sort": "不是有效的排序"})
	}
	now := s.ipIntelNow()
	base, err := s.ipIntelBase(ctx, now)
	if err != nil {
		return IPIntelSourcesView{}, err
	}
	q := strings.ToLower(strings.TrimSpace(f.Q))
	var out IPIntelSourcesView
	out.Truncated = len(base) >= ipIntelSourceLimit
	kept := make([]ipIntelSrc, 0, len(base))
	for _, b := range base {
		if f.Kind != "" && b.net.Kind != f.Kind {
			continue
		}
		if f.Category != "" && b.category != f.Category {
			continue
		}
		if q != "" && !ipIntelMatch(b, q) {
			continue
		}
		out.Counts.All++
		switch b.status {
		case IPIntelStatusLive:
			out.Counts.Live++
		case IPIntelStatusPending:
			out.Counts.Pending++
		default:
			out.Counts.Ended++
		}
		if b.repeat {
			out.Counts.Repeat++
		}
		if !ipIntelStatusMatch(b, f.Status) {
			continue
		}
		kept = append(kept, b)
	}
	out.Total = int64(len(kept))
	switch f.Sort {
	case "bans":
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].row.Bans > kept[j].row.Bans })
	case "duration":
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].row.EffSeconds > kept[j].row.EffSeconds })
	}
	if f.Offset >= len(kept) {
		out.Sources = []IPIntelSourceView{}
		return out, nil
	}
	end := f.Offset + f.Limit
	if end > len(kept) {
		end = len(kept)
	}
	page := kept[f.Offset:end]
	out.Sources = make([]IPIntelSourceView, 0, len(page))
	prefixes := make([]string, 0, len(page))
	for _, b := range page {
		prefixes = append(prefixes, b.row.Prefix)
	}
	since := ipIntelDayStart(now).AddDate(0, 0, -29)
	act, err := s.repo.IPIntelActivity(ctx, prefixes, since)
	if err != nil {
		return out, err
	}
	pres, err := s.repo.IPIntelPresence(ctx, prefixes, since)
	if err != nil {
		return out, err
	}
	daily, err := s.repo.IPIntelDaily(ctx, prefixes, since)
	if err != nil {
		return out, err
	}
	actBy := map[string][]IPIntelAction{}
	evBy := map[string]int64{}
	for _, a := range act {
		actBy[a.Prefix] = append(actBy[a.Prefix], IPIntelAction{Scenario: DefenseScenarioName(a.Scenario), Events: a.Events})
		evBy[a.Prefix] += a.Events
	}
	presBy := map[string]repo.IPIntelPresenceRow{}
	for _, p := range pres {
		presBy[p.Prefix] = p
	}
	dayIdx := map[string]int{}
	for i := 0; i < 30; i++ {
		dayIdx[since.In(ipIntelLoc).AddDate(0, 0, i).Format("2006-01-02")] = i
	}
	dailyBy := map[string][]int64{}
	for _, d := range daily {
		i, ok := dayIdx[d.Day]
		if !ok {
			continue
		}
		if dailyBy[d.Prefix] == nil {
			dailyBy[d.Prefix] = make([]int64, 30)
		}
		dailyBy[d.Prefix][i] = d.Events
	}
	for _, b := range page {
		v := IPIntelSourceView{Prefix: b.row.Prefix, Net: b.net, Owner: b.owner, OwnerFrom: b.ownerFrom, Status: b.status, LiveUntil: utcTimePtr(b.row.LiveUntil),
			Category: b.category, Origin: b.row.LastOrigin, Bans: b.row.Bans, MaxStrikes: b.row.MaxStrikes, SetSeconds: b.row.SetSeconds, EffSeconds: b.row.EffSeconds,
			FirstBan: b.row.FirstBan.UTC(), LastBan: b.row.LastBan.UTC(), Events: evBy[b.row.Prefix], Daily: dailyBy[b.row.Prefix]}
		if v.Daily == nil {
			v.Daily = make([]int64, 30)
		}
		acts := actBy[b.row.Prefix]
		sort.Slice(acts, func(i, j int) bool {
			if acts[i].Events != acts[j].Events {
				return acts[i].Events > acts[j].Events
			}
			return acts[i].Scenario < acts[j].Scenario
		})
		if len(acts) > 4 {
			acts = acts[:4]
		}
		v.Actions = acts
		if p, ok := presBy[b.row.Prefix]; ok {
			t := p.LastSeen.UTC()
			v.LastSeen, v.Servers = &t, p.Servers
		}
		out.Sources = append(out.Sources, v)
	}
	return out, nil
}

func ipIntelStatusMatch(b ipIntelSrc, status string) bool {
	switch status {
	case "":
		return true
	case "repeat":
		return b.repeat
	case "ended":
		return b.status == IPIntelStatusExpired || b.status == IPIntelStatusRevoked
	default:
		return b.status == status
	}
}

func ipIntelMatch(b ipIntelSrc, q string) bool {
	// AS 号按页面上的写法「as13335」比，照着抄进来的、只写数字的都能命中
	return strings.Contains(strings.ToLower(b.row.Prefix), q) || strings.Contains(strings.ToLower(b.owner), q) ||
		strings.Contains(strings.ToLower(b.net.ASName), q) || (b.net.ASN != 0 && strings.Contains("as"+strconv.FormatUint(uint64(b.net.ASN), 10), q))
}

func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
