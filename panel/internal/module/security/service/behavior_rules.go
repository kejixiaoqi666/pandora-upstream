package service

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 账号行为规则：只读最近几天的订阅拉取，按一组便宜的、可解释的规则给账号打分。
// 判定（watch / would_ban）只是记录，不会自己停用账号、改名单或重置令牌；处置由人在案件里做。
//
// 网关原有 16 条规则里，这里做了 11 条：用面板已有的数据（拉取日志、来源网络分类、订阅开通时间、流量）能算的都做了。
// 没做的 5 条及原因：
//   - foreign_paid_no_activity_48h、entry_ip_change_subscription_correlation：V-76 已做成「入口」家族（login_source_rules.go），
//     登录、注册成功时在内存里归类来源、只存归类结果，不解封审计里的 IP；
//   - device_tz_country_mismatch（时区与 IP 国家不符）：客户端不上报时区；
//   - account_multi_device、device_multi_account：没有设备指纹；用节点上的在线来源地址近似，见 node_side.go 的三条「节点」家族规则。

// 判定线与窗口。数值是经验值，规则作业和后台说明都读这里。
const (
	behaviorWindow = 7 * 24 * time.Hour
	// 账号总分到 flagScore 且命中至少 flagRules 条不同规则才进判定；再有强证据且分到 banScore 才是「本应拉黑」。
	flagScore = 50
	flagRules = 2
	banScore  = 80

	VerdictWatch    = "watch"
	VerdictWouldBan = "would_ban"
)

// 规则编号。
const (
	RuleHighRateAnomaly  = "high_subscription_high_anomaly"
	RuleSharedToken      = "shared_token_pattern"
	RuleUAAnomaly        = "independent_ua_anomaly"
	RuleCrossCountry     = "cross_country_concurrency_10m"
	RuleMultiClient      = "multi_ua_client_family"
	RuleFixedInterval    = "fixed_interval_fetch"
	RulePurchaseBurst    = "purchase_day_subscription_burst"
	RuleMultiNetwork     = "multi_ip_country_asn"
	RuleDatacenterSource = "datacenter_vpn_tor_proxy"
	RuleSharedIP         = "shared_ip_weak_signal"
	RulePullWithoutUse   = "pull_without_use"
	RuleBrowserDC        = "browser_ua_datacenter_pull"
)

// RuleDef 是一条规则的目录项：编号、名称、家族、权重和给人看的说明。
type RuleDef struct {
	Code      string
	Name      string
	Family    string
	Weight    int
	Strong    bool // 强证据：「本应拉黑」至少要有一条
	Desc      string
	Threshold string
}

// RuleDefs 是规则目录，后台页面和判定共用，顺序固定。
var RuleDefs = []RuleDef{
	{RuleSharedToken, "疑似共享订阅", "共享", 35, true, "同一个订阅在一天内被很多个不同网络使用", "24 小时内 ≥ 8 个来源 IP 且 ≥ 4 个不同 AS"},
	{RuleCrossCountry, "跨国十分钟并发", "共享", 40, true, "十分钟内同一订阅从两个不同国家拉取（机房与 Tor 来源不算）", "≥ 2 次"},
	{RuleSharedIP, "多个账号共用 IP", "共享", 10, false, "账号的住宅或移动来源 IP 同时被其他多个账号使用", "同一 IP ≥ 3 个其他账号"},
	{RuleHighRateAnomaly, "高频拉取且来源分散", "频率", 25, false, "一天内拉取次数很高，并且来源 IP 不少", "24 小时内 ≥ 200 次且 ≥ 5 个来源 IP"},
	{RulePurchaseBurst, "开通当天高频拉取", "频率", 15, false, "订阅开通后一天内拉取次数异常多", "开通后 24 小时内 ≥ 50 次"},
	{RuleFixedInterval, "固定间隔抓取", "频率", 5, false, "拉取间隔几乎一模一样，像脚本定时抓取（客户端自动更新也会这样，所以分很低）", "≥ 12 次且间隔波动 < 3%"},
	{RuleUAAnomaly, "客户端标识异常", "客户端", 15, false, "用脚本库、空标识或认不出的客户端拉订阅", "近 7 天 ≥ 3 次"},
	{RuleBrowserDC, "浏览器标识从机房拉订阅", "客户端", 15, false, "用浏览器标识（Mozilla/…）从机房、云厂商或 Tor 来源拉订阅：真浏览器很少这样用，多半是脚本在伪装浏览器（订阅客户端有自己的标识，不算浏览器）", "近 7 天 ≥ 3 次，且来源把握为高"},
	{RuleMultiClient, "多种客户端", "客户端", 15, false, "同一个订阅用了很多种不同的客户端", "近 7 天 ≥ 4 种"},
	{RuleMultiNetwork, "多国家或多网络", "来源", 20, false, "近 7 天的来源横跨很多国家或网络", "≥ 3 个国家或 ≥ 6 个 AS"},
	{RuleDatacenterSource, "机房 / 代理来源", "来源", 15, false, "相当比例的拉取来自机房、云厂商或 Tor 出口", "占比 ≥ 30% 且 ≥ 3 次"},
	{RulePullWithoutUse, "只拉订阅不用流量", "使用", 20, false, "订阅有效却一直在拉，近 7 天一点流量都没用", "有效订阅、开通 ≥ 3 天、≥ 20 次拉取、流量为 0"},
	{RuleNodeMultiDevice, "节点多设备在线", "节点", 20, false, "同一个账号在节点上一天里用了很多不同的来源地址（设备键就是来源地址，手机换网也会增加，所以分不高）", "近 7 天内 ≥ 2 天、每天 ≥ 10 个不同来源地址"},
	{RuleNodeSharedDevice, "节点来源被多个账号共用", "节点", 10, false, "账号在节点上用过的来源地址，同时被其他多个账号使用（可能是共享出口，也可能是同一个人开了多个号）", "同一来源地址 ≥ 3 个账号"},
	{RuleNodeScannerLink, "节点来源被标过扫描", "节点", 30, false, "账号在节点上用过的来源地址，被节点防御层标过多端口探测、端口扫描或扫描工具指纹", "近 7 天 ≥ 3 条扫描类事件"},
	{RuleForeignPaidIdle, "境外注册付款后没有使用", "入口", 25, false, "从境外注册、已经付了钱，开通 48 小时后订阅一次都没拉成功、流量也是 0", "境外注册 + 已付款 + 开通 ≥ 48 小时 + 近 7 天无成功拉取 + 流量为 0（只对上线后登录或注册的账号生效）"},
	{RuleEntryMismatch, "登录地与订阅拉取地对不上", "入口", 15, false, "近 7 天登录面板的国家，和拉订阅的国家没有一个相同（拉订阅经代理时也会这样，所以分低）", "有登录来源、≥ 3 次成功拉取，两边国家没有交集（只算认得出国家的）"},
}

var ruleByCode = func() map[string]RuleDef {
	m := make(map[string]RuleDef, len(RuleDefs))
	for _, d := range RuleDefs {
		m[d.Code] = d
	}
	return m
}()

// RuleDefOf 按编号查规则目录项。
func RuleDefOf(code string) (RuleDef, bool) {
	d, ok := ruleByCode[code]
	return d, ok
}

// obs 是规则看到的一次拉取：时间、来源、客户端和这个来源的网络分类与上下文。
type obs struct {
	at     time.Time
	ip     string
	ua     string
	family string
	ok     bool // 成功或过期提示算一次真拉取；其余是失败
	own    bool // 自家机器或登记的自建中转出口
	shared bool // 全站共用公共出口（如共享用户 >= sharedExitMin）
	class  ipintel.Class
}

// acctInput 是一个账号这一轮的全部输入。
type acctInput struct {
	id    uuid.UUID
	obs   []obs // 按时间从旧到新
	fact  AccountFact
	hasFt bool
}

// Hit 是账号命中的一条规则：得分和给人看的证据。
type Hit struct {
	Code     string
	Score    int
	Evidence map[string]any
}

// Judgement 是账号这一轮的总判定。
type Judgement struct {
	Verdict string // 空 = 不进判定
	Score   int
	Rules   int
	Strong  bool
}

// judge 把命中汇总成判定。
func judge(hits []Hit) Judgement {
	var j Judgement
	for _, h := range hits {
		j.Score += h.Score
		j.Rules++
		if d, ok := ruleByCode[h.Code]; ok && d.Strong {
			j.Strong = true
		}
	}
	if j.Score < flagScore || j.Rules < flagRules {
		return Judgement{Score: j.Score, Rules: j.Rules, Strong: j.Strong}
	}
	j.Verdict = VerdictWatch
	if j.Strong && j.Score >= banScore {
		j.Verdict = VerdictWouldBan
	}
	return j
}

func weightOf(code string) int { return ruleByCode[code].Weight }

func isDCLike(c ipintel.Class) bool {
	return c.Confidence == ipintel.ConfHigh && (c.Kind == ipintel.KindDatacenter || c.Kind == ipintel.KindTor || c.Kind == ipintel.KindScanner)
}

func isProxyClass(c ipintel.Class) bool {
	if isDCLike(c) {
		return true
	}
	return c.Confidence == ipintel.ConfMedium && (c.Kind == ipintel.KindDatacenter || c.Kind == ipintel.KindTor || c.Kind == ipintel.KindScanner)
}

// evalAccount 对一个账号跑全部规则。sharedIP 是「这个规范网段被几个账号用过」（全体账号，同一轮算好的），now 是评估时间。
func evalAccount(a acctInput, sharedIP map[string]int, now time.Time) []Hit {
	var pulls []obs
	for _, o := range a.obs {
		if o.ok {
			pulls = append(pulls, o)
		}
	}
	if len(pulls) == 0 {
		return nil
	}
	var hits []Hit
	add := func(code string, ev map[string]any) {
		hits = append(hits, Hit{Code: code, Score: weightOf(code), Evidence: ev})
	}

	// 滑动 24 小时窗口里的最大拉取数、不同净来源网段数（排除自有与共用出口，IPv6 折叠 /64）和不同 AS 数
	var cleanPulls []obs
	for _, o := range pulls {
		if !o.own && !o.shared {
			cleanPulls = append(cleanPulls, o)
		}
	}
	maxPulls, maxIPs, maxASNs := 0, 0, 0
	lo := 0
	ipCnt, asnCnt := map[string]int{}, map[uint32]int{}
	for hi := range cleanPulls {
		nk := sourceNet(cleanPulls[hi].ip)
		ipCnt[nk]++
		if asn := cleanPulls[hi].class.ASN; asn != 0 {
			asnCnt[asn]++
		}
		for cleanPulls[hi].at.Sub(cleanPulls[lo].at) > 24*time.Hour {
			onk := sourceNet(cleanPulls[lo].ip)
			if ipCnt[onk]--; ipCnt[onk] == 0 {
				delete(ipCnt, onk)
			}
			if asn := cleanPulls[lo].class.ASN; asn != 0 {
				if asnCnt[asn]--; asnCnt[asn] == 0 {
					delete(asnCnt, asn)
				}
			}
			lo++
		}
		maxPulls = max(maxPulls, hi-lo+1)
		maxIPs = max(maxIPs, len(ipCnt))
		maxASNs = max(maxASNs, len(asnCnt))
	}
	if maxIPs >= 8 && maxASNs >= 4 {
		add(RuleSharedToken, map[string]any{"ips_24h": maxIPs, "asns_24h": maxASNs})
	}
	if maxPulls >= 200 && maxIPs >= 5 {
		add(RuleHighRateAnomaly, map[string]any{"pulls_24h": maxPulls, "ips_24h": maxIPs})
	}

	// 跨国十分钟并发：相邻的两次干净拉取间隔 ≤ 10 分钟，国家不同，两边都不是自有/共用出口或高中把握机房/代理
	cross := 0
	for i := 1; i < len(cleanPulls); i++ {
		p, c := cleanPulls[i-1], cleanPulls[i]
		if c.at.Sub(p.at) > 10*time.Minute || p.class.Country == "" || c.class.Country == "" || p.class.Country == c.class.Country {
			continue
		}
		if isProxyClass(p.class) || isProxyClass(c.class) {
			continue
		}
		cross++
	}
	if cross >= 2 {
		add(RuleCrossCountry, map[string]any{"times": cross})
	}

	// 客户端标识异常、客户端种类
	badUA, browserDC, families := 0, 0, map[string]struct{}{}
	for _, o := range pulls {
		p, _ := uaPoints(o.ua)
		if p >= pointsUAUnknown && p != pointsUABrowser {
			badUA++
		}
		if !o.own && p == pointsUABrowser && isDCLike(o.class) {
			browserDC++
		}
		if !o.own {
			if f := strings.ToLower(o.family); f != "" && f != "unknown" {
				families[f] = struct{}{}
			}
		}
	}
	if badUA >= 3 {
		add(RuleUAAnomaly, map[string]any{"times": badUA})
	}
	if browserDC >= 3 {
		add(RuleBrowserDC, map[string]any{"times": browserDC})
	}
	if len(families) >= 4 {
		add(RuleMultiClient, map[string]any{"families": sortedKeys(families)})
	}

	// 固定间隔
	if len(pulls) >= 12 {
		if mean, cv := intervalStats(pulls); mean >= 5*time.Minute && mean <= 24*time.Hour && cv < 0.03 {
			add(RuleFixedInterval, map[string]any{"pulls": len(pulls), "mean_minutes": int(mean.Minutes()), "cv": math.Round(cv*1000) / 1000})
		}
	}

	// 国家、AS、机房来源占比（排除自有出口后统计真实来源多样性）
	countries, asns := map[string]struct{}{}, map[uint32]struct{}{}
	dc := 0
	for _, o := range pulls {
		if o.own || o.shared {
			continue
		}
		if o.class.Country != "" {
			countries[o.class.Country] = struct{}{}
		}
		if o.class.ASN != 0 {
			asns[o.class.ASN] = struct{}{}
		}
		if isDCLike(o.class) {
			dc++
		}
	}
	if len(countries) >= 3 || len(asns) >= 6 {
		add(RuleMultiNetwork, map[string]any{"countries": len(countries), "asns": len(asns)})
	}
	if len(cleanPulls) > 0 && dc >= 3 && float64(dc)/float64(len(cleanPulls)) >= 0.3 {
		add(RuleDatacenterSource, map[string]any{"pulls": dc, "of": len(cleanPulls)})
	}

	// 共用 IP：账号的住宅或移动干净来源被 ≥ 3 个其他账号用过（排除自有出口、共用公共出口及机房）
	sharedMax, seen := 0, map[string]struct{}{}
	for _, o := range cleanPulls {
		nk := sourceNet(o.ip)
		if _, dup := seen[nk]; dup || isProxyClass(o.class) {
			continue
		}
		seen[nk] = struct{}{}
		if n := sharedIP[nk] - 1; n > sharedMax {
			sharedMax = n
		}
	}
	if sharedMax >= 3 {
		add(RuleSharedIP, map[string]any{"other_accounts": sharedMax})
	}

	if a.hasFt {
		if !a.fact.Created.IsZero() {
			end := a.fact.Created.Add(24 * time.Hour)
			n := 0
			for _, o := range pulls {
				if !o.at.Before(a.fact.Created) && o.at.Before(end) {
					n++
				}
			}
			if n >= 50 {
				add(RulePurchaseBurst, map[string]any{"pulls": n})
			}
		}
		if a.fact.Active && !a.fact.Created.IsZero() && now.Sub(a.fact.Created) >= 72*time.Hour && len(pulls) >= 20 && a.fact.UsedBytes == 0 {
			add(RulePullWithoutUse, map[string]any{"pulls": len(pulls)})
		}
	}
	return hits
}

// intervalStats 返回相邻拉取间隔的平均值和变异系数（标准差 / 平均值）。
func intervalStats(pulls []obs) (time.Duration, float64) {
	gaps := make([]float64, 0, len(pulls)-1)
	for i := 1; i < len(pulls); i++ {
		gaps = append(gaps, pulls[i].at.Sub(pulls[i-1].at).Seconds())
	}
	var sum float64
	for _, g := range gaps {
		sum += g
	}
	mean := sum / float64(len(gaps))
	if mean <= 0 {
		return 0, 1
	}
	var sq float64
	for _, g := range gaps {
		sq += (g - mean) * (g - mean)
	}
	return time.Duration(mean * float64(time.Second)), math.Sqrt(sq/float64(len(gaps))) / mean
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
