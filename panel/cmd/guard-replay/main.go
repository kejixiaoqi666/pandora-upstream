package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

type datasetFile struct {
	Generated string        `json:"generated"`
	Note      string        `json:"note"`
	Users     []datasetUser `json:"users"`
}

type datasetUser struct {
	ID              string              `json:"id"`
	Label           string              `json:"label"`
	LabelReason     string              `json:"label_reason"`
	LabelAt         string              `json:"label_at"`
	Verdict         *datasetVerdict     `json:"verdict"`
	RuleHits        []datasetRuleHit    `json:"rule_hits"`
	LoginSources    []datasetLoginSrc   `json:"login_sources"`
	Usage30d        []datasetUsageDay   `json:"usage_30d"`
	Subscriptions   []datasetSub        `json:"subscriptions"`
	IPs             []datasetIP         `json:"ips"`
	Events          []datasetEvent      `json:"events"`
	Fetches         []datasetFetch      `json:"fetches"`
	FetchSources7d  int                 `json:"fetch_sources_7d"`
	DefenseSources  []datasetDefenseSrc `json:"defense_sources"`
	RelatedAccounts int                 `json:"related_accounts"`
	NodeAccessTotal int                 `json:"node_access_total"`
	NodeAccess      []datasetNodeAccess `json:"node_access"`
}

type datasetVerdict struct {
	Verdict string `json:"verdict"`
	Score   int    `json:"score"`
	Rules   int    `json:"rules"`
	Strong  bool   `json:"strong"`
}

type datasetRuleHit struct {
	RuleCode string         `json:"rule_code"`
	Score    int            `json:"score"`
	Evidence map[string]any `json:"evidence"`
}

type datasetLoginSrc struct {
	ASN        int    `json:"asn"`
	Country    string `json:"country"`
	Kind       string `json:"kind"`
	Domestic   bool   `json:"domestic"`
	Registered bool   `json:"registered"`
	Hits       int    `json:"hits"`
	LastAt     string `json:"last_at"`
}

type datasetUsageDay struct {
	Day string  `json:"day"`
	GB  float64 `json:"gb"`
}

type datasetSub struct {
	Status      string  `json:"status"`
	Permanent   bool    `json:"permanent"`
	Reseller    bool    `json:"reseller"`
	DeviceLimit *int    `json:"device_limit"`
	Interval    string  `json:"interval"`
	Amount      float64 `json:"amount"`
	Created     string  `json:"created"`
}

type datasetIP struct {
	ID             string `json:"id"`
	Net            string `json:"net"`
	V              int    `json:"v"`
	Own            bool   `json:"own"`
	Blacklist      bool   `json:"blacklist"`
	InsiderSrc     bool   `json:"insider_src"`
	InsiderSrcNet  bool   `json:"insider_src_net"`
	Count          int    `json:"count"`
	AccountsSameIP int    `json:"accounts_same_ip"`
	Geo            string `json:"geo"`
	NetworkKind    string `json:"network_kind"`
}

type datasetEvent struct {
	Action string `json:"action"`
	IP     string `json:"ip"`
	UA     string `json:"ua"`
	At     string `json:"at"`
}

type datasetFetchIP struct {
	ID            string `json:"id"`
	Net           string `json:"net"`
	V             int    `json:"v"`
	Own           bool   `json:"own"`
	Blacklist     bool   `json:"blacklist"`
	InsiderSrc    bool   `json:"insider_src"`
	InsiderSrcNet bool   `json:"insider_src_net"`
}

type datasetFetch struct {
	IP     datasetFetchIP `json:"ip"`
	UA     string         `json:"ua"`
	Family string         `json:"family"`
	Result string         `json:"result"`
	Format string         `json:"format"`
	At     string         `json:"at"`
}

type datasetDefenseEv struct {
	Code   string `json:"code"`
	Points int    `json:"points"`
	Detail string `json:"detail"`
}

type datasetDefenseSrc struct {
	Kind       string             `json:"kind"`
	Domestic   bool               `json:"domestic"`
	ASN        uint32             `json:"asn"`
	ASName     string             `json:"as_name"`
	Country    string             `json:"country"`
	Confidence string             `json:"confidence"`
	Score      int                `json:"score"`
	Band       string             `json:"band"`
	Src        *datasetFetchIP    `json:"src"`
	Evidence   []datasetDefenseEv `json:"evidence"`
}

type datasetNodeAccess struct {
	Day         string `json:"day"`
	SrcNet      string `json:"src_net"`
	Geo         string `json:"geo"`
	NetworkKind string `json:"network_kind"`
	Dst         string `json:"dst"`
	DstCheck    bool   `json:"dst_check"`
}

type globalIPMeta struct {
	class       ipintel.Class
	sharedUsers int
	own         bool
}

func main() {
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(2)
	}
	raw, err := os.ReadFile(cfg.dataPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取数据集失败 %s: %v\n", cfg.dataPath, err)
		os.Exit(1)
	}
	var ds datasetFile
	if err := json.Unmarshal(raw, &ds); err != nil {
		fmt.Fprintf(os.Stderr, "解析数据集 JSON 失败: %v\n", err)
		os.Exit(1)
	}

	// 全局参考时间与全局 IP 元信息索引（只从各账号自带 defense_sources / ips 聚合匿名字段）
	now := parseRefTime(ds.Generated)
	globalMeta := buildGlobalIPMeta(ds.Users)

	inputs := make([]securitysvc.V2AccountInput, 0, len(ds.Users))
	byID := make(map[string]datasetUser, len(ds.Users))
	for _, u := range ds.Users {
		byID[u.ID] = u
		inputs = append(inputs, toV2Input(now, u, globalMeta))
	}

	results := securitysvc.EvalBatchV2(now, inputs, securitysvc.DefaultV2Config())
	report := renderReport(ds, byID, results)
	fmt.Print(report)
	if cfg.outMD != "" {
		if err := os.WriteFile(cfg.outMD, []byte(report), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "写入报告失败 %s: %v\n", cfg.outMD, err)
			os.Exit(1)
		}
	}
}

type replayFlags struct {
	dataPath string
	outMD    string
}

func parseFlags(args []string) (replayFlags, error) {
	var cfg replayFlags
	fs := flag.NewFlagSet("guard-replay", flag.ContinueOnError)
	fs.StringVar(&cfg.dataPath, "data", "", "脱敏 JSON 数据集路径（必填，需位于仓库外部目录）")
	fs.StringVar(&cfg.outMD, "md", "", "可选：输出详细 Markdown 回放对照报告路径")
	if err := fs.Parse(args); err != nil {
		return replayFlags{}, err
	}
	if strings.TrimSpace(cfg.dataPath) == "" {
		return replayFlags{}, fmt.Errorf("缺少必填参数 -data（示例：go run ./cmd/guard-replay -data <DATA_DIR>/dataset.json）")
	}
	return cfg, nil
}

func parseRefTime(gen string) time.Time {
	if t, err := time.Parse("2006-01-02", strings.TrimSpace(gen)); err == nil {
		return t.Add(24 * time.Hour)
	}
	return time.Now().UTC()
}

func buildGlobalIPMeta(users []datasetUser) map[string]globalIPMeta {
	out := map[string]globalIPMeta{}
	for _, u := range users {
		for _, ip := range u.IPs {
			m := out[ip.ID]
			m.own = m.own || ip.Own
			if ip.AccountsSameIP > m.sharedUsers {
				m.sharedUsers = ip.AccountsSameIP
			}
			if m.class.Kind == "" && ip.NetworkKind != "" {
				m.class.Kind = mapKind(ip.NetworkKind)
			}
			if m.class.Country == "" && strings.HasPrefix(ip.Geo, "中国 ") && !isHKMoTw(ip.Geo) {
				m.class.Country = "CN"
				m.class.Domestic = true
			}
			out[ip.ID] = m
		}
		for _, ds := range u.DefenseSources {
			if ds.Src == nil || ds.Src.ID == "" {
				continue
			}
			m := out[ds.Src.ID]
			m.own = m.own || ds.Src.Own
			m.class = ipintel.Class{
				Kind:       mapKind(ds.Kind),
				Confidence: ipintel.Confidence(ds.Confidence),
				Domestic:   ds.Domestic,
				ASN:        ds.ASN,
				ASName:     ds.ASName,
				Country:    ds.Country,
			}
			out[ds.Src.ID] = m
		}
	}
	return out
}

func mapKind(k string) ipintel.Kind {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "datacenter":
		return ipintel.KindDatacenter
	case "mobile":
		return ipintel.KindMobile
	case "residential", "isp":
		return ipintel.KindISP
	case "education":
		return ipintel.KindEducation
	case "tor":
		return ipintel.KindTor
	case "scanner":
		return ipintel.KindScanner
	case "private", "loopback":
		return ipintel.KindPrivate
	default:
		return ipintel.KindUnknown
	}
}

func isHKMoTw(geo string) bool {
	return strings.Contains(geo, "香港") || strings.Contains(geo, "澳门") || strings.Contains(geo, "台湾")
}

func toV2Input(now time.Time, u datasetUser, global map[string]globalIPMeta) securitysvc.V2AccountInput {
	in := securitysvc.V2AccountInput{
		AccountID:         u.ID,
		FetchSources7dRaw: u.FetchSources7d,
	}

	cutoff7d := now.Add(-7 * 24 * time.Hour)
	for _, day := range u.Usage30d {
		in.Usage.Total30dGB += day.GB
		if day.GB > 0.001 {
			in.Usage.ActiveDays++
		}
		if day.GB > in.Usage.MaxDayGB {
			in.Usage.MaxDayGB = day.GB
		}
		if dt, err := time.Parse("2006-01-02", day.Day); err == nil && !dt.Before(cutoff7d) {
			in.Usage.Recent7dGB += day.GB
			if day.GB > 0.001 {
				in.Usage.Recent7dActiveDays++
			}
		}
	}

	hasActive, reseller := false, false
	for _, s := range u.Subscriptions {
		if s.Reseller {
			reseller = true
		}
		if s.Status == "active" {
			hasActive = true
		}
	}
	in.Usage.HasActiveSub = hasActive
	in.Usage.IsResellerOwner = reseller

	localIPs := map[string]datasetIP{}
	for _, ip := range u.IPs {
		localIPs[ip.ID] = ip
		m := global[ip.ID]
		in.PanelIPs = append(in.PanelIPs, securitysvc.V2PanelIP{
			IPKey:       ip.ID,
			NetKey:      ip.Net,
			Own:         ip.Own,
			Blacklist:   ip.Blacklist,
			InsiderSrc:  ip.InsiderSrc,
			InsiderNet:  ip.InsiderSrcNet,
			SharedUsers: max(ip.AccountsSameIP, m.sharedUsers),
			Class:       m.class,
			Count:       ip.Count,
		})
	}

	for _, f := range u.Fetches {
		at, err := time.Parse(time.RFC3339, f.At)
		if err != nil {
			at = now
		}
		gm := global[f.IP.ID]
		lip := localIPs[f.IP.ID]
		shared := max(gm.sharedUsers, lip.AccountsSameIP)
		in.Fetches = append(in.Fetches, securitysvc.V2FetchObs{
			At:          at,
			IPKey:       f.IP.ID,
			NetKey:      f.IP.Net,
			IsV6:        f.IP.V == 6,
			UA:          f.UA,
			Family:      f.Family,
			Result:      f.Result,
			Own:         f.IP.Own || gm.own,
			SharedExit:  !f.IP.Own && shared >= 10,
			SharedUsers: shared,
			Blacklist:   f.IP.Blacklist,
			InsiderSrc:  f.IP.InsiderSrc,
			InsiderNet:  f.IP.InsiderSrcNet,
			Class:       gm.class,
		})
	}

	in.Node = summarizeNodeAccess(u)
	return in
}

func summarizeNodeAccess(u datasetUser) securitysvc.V2NodeAccessSummary {
	var out securitysvc.V2NodeAccessSummary
	out.TotalEvents = u.NodeAccessTotal
	dayNets := map[string]map[string]struct{}{}
	allNets := map[string]struct{}{}
	provs := map[string]struct{}{}
	dsts := map[string]struct{}{}

	for _, na := range u.NodeAccess {
		if na.DstCheck {
			out.CheckOnlyCount++
		} else {
			out.NonCheckCount++
			if na.Dst != "" {
				dsts[na.Dst] = struct{}{}
			}
		}
		nk := strings.ToLower(na.NetworkKind)
		if (nk == "residential" || nk == "mobile") && na.SrcNet != "" {
			allNets[na.SrcNet] = struct{}{}
			m := dayNets[na.Day]
			if m == nil {
				m = map[string]struct{}{}
				dayNets[na.Day] = m
			}
			m[na.SrcNet] = struct{}{}
			if p := extractCNProvince(na.Geo); p != "" {
				provs[p] = struct{}{}
			}
		}
	}
	out.CleanResMobNets = len(allNets)
	for _, m := range dayNets {
		if len(m) > out.MaxResMobNetsPerDay {
			out.MaxResMobNetsPerDay = len(m)
		}
	}
	for p := range provs {
		out.Provinces = append(out.Provinces, p)
	}
	sort.Strings(out.Provinces)
	out.DomesticProvinces = len(out.Provinces)
	out.DistinctRealDsts = len(dsts)

	// 检查原有 node_scanner_link 是否全部源于共用/自有出口
	hasOldScannerHit := false
	for _, h := range u.RuleHits {
		if h.RuleCode == securitysvc.RuleNodeScannerLink {
			hasOldScannerHit = true
		}
	}
	hasDedicated := false
	for _, ds := range u.DefenseSources {
		if ds.Src == nil {
			continue
		}
		sharedPanel := false
		for _, ev := range ds.Evidence {
			if ev.Code == "panel_shared" {
				sharedPanel = true
			}
		}
		if !ds.Src.Own && !sharedPanel && ds.Score >= 60 {
			hasDedicated = true
		}
	}
	if hasOldScannerHit {
		if hasDedicated {
			out.DedicatedScannerEvents = 3
		} else {
			out.ScannerSuppressedCount = 1
		}
	}
	return out
}

func extractCNProvince(geo string) string {
	parts := strings.Fields(geo)
	if len(parts) >= 2 && parts[0] == "中国" && !isHKMoTw(geo) {
		return parts[1]
	}
	return ""
}

func renderReport(ds datasetFile, byID map[string]datasetUser, results []securitysvc.V2Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 离线双轨回放对比报告（样本生成日 %s，共 %d 账号）\n\n", ds.Generated, len(results))

	labelOrder := []string{"用户坐实内鬼", "运营认定内鬼", "复核后移出", "风控would_ban未处置", "风控watch", "随机正常付费"}
	type cohortAgg struct {
		n           int
		oldNone     int
		oldWatch    int
		oldBan      int
		v2None      int
		v2Observe   int
		v2CoUse     int
		v2WatchGrp  int
		v2Resell    int
		v2Insider   int
		v2Abuse     int
		ownExcluded int
	}
	aggs := map[string]*cohortAgg{}
	for _, l := range labelOrder {
		aggs[l] = &cohortAgg{}
	}

	resByID := map[string]securitysvc.V2Verdict{}
	for _, r := range results {
		resByID[r.AccountID] = r
		u := byID[r.AccountID]
		a := aggs[u.Label]
		if a == nil {
			a = &cohortAgg{}
			aggs[u.Label] = a
		}
		a.n++
		if u.Verdict == nil || u.Verdict.Verdict == "" {
			a.oldNone++
		} else if u.Verdict.Verdict == securitysvc.VerdictWatch {
			a.oldWatch++
		} else if u.Verdict.Verdict == securitysvc.VerdictWouldBan {
			a.oldBan++
		}
		if r.Evidence.ExcludedOwnFetches > 0 {
			a.ownExcluded++
		}
		switch r.Disposition {
		case securitysvc.V2DispositionNone:
			a.v2None++
		case securitysvc.V2DispositionObserve:
			a.v2Observe++
		case securitysvc.V2DispositionCoUseWatch:
			a.v2CoUse++
		case securitysvc.V2DispositionWatchGroup:
			a.v2WatchGrp++
		case securitysvc.V2DispositionResellAction:
			a.v2Resell++
		case securitysvc.V2DispositionInsiderCandidate:
			a.v2Insider++
		case securitysvc.V2DispositionAbuseBlock:
			a.v2Abuse++
		}
	}

	b.WriteString("## 一、分群命中与误伤总表（旧规则 vs Guard v2）\n\n")
	b.WriteString("| 弱标注分组 | 样本数 | 旧：无 | 旧：watch | 旧：would_ban | 新：正常 (`none`) | 新：观察 (`observe`) | 新：合用观察 (`co_use`) | 新：观察组诱饵 (`watch_group`) | 新：高危处置 (`insider`/`resell`/`abuse`) | 含剔除自有出口数 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, l := range labelOrder {
		a := aggs[l]
		if l == "用户坐实内鬼" && a.n == 0 {
			continue
		}
		high := a.v2Insider + a.v2Resell + a.v2Abuse
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %d | %d | %d (`I:%d R:%d A:%d`) | %d |\n",
			l, a.n, a.oldNone, a.oldWatch, a.oldBan, a.v2None, a.v2Observe, a.v2CoUse, a.v2WatchGrp, high, a.v2Insider, a.v2Resell, a.v2Abuse, a.ownExcluded)
	}

	b.WriteString("\n## 二、重点分组逐例核对（一致 / 不一致与归因）\n\n")
	for _, grp := range []string{"用户坐实内鬼", "复核后移出", "运营认定内鬼"} {
		if aggs[grp].n == 0 {
			continue
		}
		fmt.Fprintf(&b, "### %s\n\n", grp)
		for _, u := range ds.Users {
			if u.Label != grp {
				continue
			}
			r := resByID[u.ID]
			oldV := "none(0)"
			if u.Verdict != nil {
				oldV = fmt.Sprintf("%s(%d)", u.Verdict.Verdict, u.Verdict.Score)
			}
			codes := make([]string, 0, len(r.Atoms))
			for _, at := range r.Atoms {
				codes = append(codes, fmt.Sprintf("%s:%d", at.Code, at.Points))
			}
			fmt.Fprintf(&b, "- **%s** | 旧=%s → 新=`%s` (L=%d A=%d R=%d, damped=%v) | %s | 原子=%s\n",
				u.ID, oldV, r.Disposition, r.Scores.Leak, r.Scores.Abuse, r.Scores.Resell, r.Evidence.RealUsageDamped, r.Evidence.Summary, strings.Join(codes, ", "))
		}
		b.WriteString("\n")
	}

	b.WriteString("### 风控 would_ban / watch / 随机正常付费中仍被 Guard v2 标为中高风险或需关注的账号\n\n")
	for _, u := range ds.Users {
		if u.Label == "复核后移出" || u.Label == "运营认定内鬼" || u.Label == "用户坐实内鬼" {
			continue
		}
		r := resByID[u.ID]
		if r.Disposition == securitysvc.V2DispositionNone {
			continue
		}
		codes := make([]string, 0, len(r.Atoms))
		for _, at := range r.Atoms {
			codes = append(codes, fmt.Sprintf("%s:%d", at.Code, at.Points))
		}
		fmt.Fprintf(&b, "- **%s** [`%s`] | 新=`%s` (L=%d A=%d R=%d) | 30d=%.2fGB (7d=%.2fGB, %d天) | 节点省=%d 网段=%d | 原子=%s\n",
			u.ID, u.Label, r.Disposition, r.Scores.Leak, r.Scores.Abuse, r.Scores.Resell,
			r.Evidence.Usage30dGB, r.Evidence.Usage7dGB, r.Evidence.ActiveUsageDays,
			len(r.Evidence.DomesticProvinces), r.Evidence.CleanResMobNets, strings.Join(codes, ", "))
	}
	insiderSampleCount := aggs["运营认定内鬼"].n + aggs["用户坐实内鬼"].n
	fmt.Fprintf(&b, "\n## 三、防循环论证说明与独立交叉证据命中拆解（人工点名与用户坐实共 %d 例）\n\n", insiderSampleCount)
	b.WriteString("| 账号 | 标签原因摘要 | 命中独立正交证据或自有出口洗白异常 | Guard v2 最终去向 |\n")
	b.WriteString("|---|---|---|---|\n")
	indepCount := 0
	pureOrthoCount := 0
	for _, u := range ds.Users {
		if u.Label != "运营认定内鬼" && u.Label != "用户坐实内鬼" {
			continue
		}
		r := resByID[u.ID]
		indep, hasPureOrtho := independentAtomsOf(r)
		if len(indep) == 0 {
			continue
		}
		indepCount++
		if hasPureOrtho {
			pureOrthoCount++
		}
		fmt.Fprintf(&b, "| %s | %s | %s | `%s` |\n", u.ID, shortText(u.LabelReason, 32), strings.Join(indep, ", "), r.Disposition)
	}
	fmt.Fprintf(&b, "\n- **独立证据合计**：在人工点名与用户坐实样本中，**%d** 例命中了与「低流量+高拉取」完全正交的独立证据（情报精确命中、脚本/空 UA、跨账号同云段集群或换链后失效链接外源持续拉取），另 **%d** 例呈全部拉取走自有出口且长期零流量特征（共 **%d** 例超出单纯公网低流频拉口径）；其余仅命中低流量背离的灰区账号先进**人工审核清单（人点确认后才入观察组下发唯一诱饵 `watch_group`，不自动入组）**，须等唯一诱饵被外部探测或封锁后才坐实为 `confirmed_insider`。\n\n", pureOrthoCount, indepCount-pureOrthoCount, indepCount)

	if aggs["用户坐实内鬼"].n > 0 {
		ca := aggs["用户坐实内鬼"]
		fmt.Fprintf(&b, "### 用户坐实内鬼真标签核对（共 %d 例）\n\n", ca.n)
	}

	b.WriteString("> 复现命令（需提供仓库外脱敏数据路径）：`cd panel && go run ./cmd/guard-replay -data <DATA_DIR>/dataset.json`\n")
	return b.String()
}

func independentAtomsOf(v securitysvc.V2Verdict) ([]string, bool) {
	var out []string
	pureOrtho := false
	for _, at := range v.Atoms {
		switch at.Code {
		case "insider_intel_exact", "insider_intel_net", "blacklist_fetch_hit",
			"script_ua_fetch", "empty_ua_low_usage", "browser_dc_fetch",
			"coordinated_cloud_cluster", "dedicated_node_scanner",
			"revoked_link_foreign_pull":
			out = append(out, fmt.Sprintf("%s:%d", at.Code, at.Points))
			pureOrtho = true
		case "own_only_zero_usage_pull":
			out = append(out, fmt.Sprintf("%s:%d", at.Code, at.Points))
		}
	}
	return out, pureOrtho
}

func shortText(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}
