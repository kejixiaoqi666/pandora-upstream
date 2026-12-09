package service

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// Guard v2 多维去重评估引擎（docs/security/guard-redesign/README.md）：
//   1. Layer 0 上下文清洗：剔除自有基础设施/出口（Own）、共用公共出口（SharedExit）、中/高把握机房与中转；IPv6 折叠 /64（集群再聚合 /48）。
//   2. Layer 1 同源证据去重：把原来重复计分的 17 条规则收束进 4 个互不复计的证据簇。
//   3. Layer 2 三维正交评估：拆开「内鬼/外泄 (Leak)」「主动探测/攻击 (Abuse)」「合用/倒卖 (Resell)」，叠加真实使用阻尼（防重度正常用户误杀）与两轮对抗补丁。
//   4. Layer 3 人工复核证据链：明确给出「剔除了多少自有/共用出口」「真实流量与活跃天数」「各轨得分与命中明细」。
//
// 类型与常量定义在 guard_v2_types.go。

// IsProxyOrDCLike 判断来源是否属于节点/代理/云机房或已知高共现公共出口（含 Medium 把握，修复旧版只认 ConfHigh 缺陷）。
func IsProxyOrDCLike(c ipintel.Class, own, shared bool) bool {
	if own || shared {
		return true
	}
	switch c.Kind {
	case ipintel.KindDatacenter, ipintel.KindTor, ipintel.KindScanner:
		return c.Confidence == ipintel.ConfHigh || c.Confidence == ipintel.ConfMedium || c.Confidence == ""
	}
	return false
}

// V2NetworkKey 把明文 IP 折叠成去噪网络键（IPv4 -> /24，IPv6 -> /48 或 /64），用于跨日/隐私扩展去重。
func V2NetworkKey(rawIP string, v6Bits int) string {
	a, err := netip.ParseAddr(strings.TrimSpace(rawIP))
	if err != nil {
		return rawIP
	}
	a = a.Unmap()
	if a.Is4() {
		if p, perr := a.Prefix(24); perr == nil {
			return p.String()
		}
		return a.String()
	}
	if v6Bits <= 0 || v6Bits > 128 {
		v6Bits = 48
	}
	if p, perr := a.Prefix(v6Bits); perr == nil {
		return p.String()
	}
	return a.String()
}

// V2UAPoints 统一并修正 UA 评分词表（对齐 ua_kind.go，补全漏网合法客户端与无头浏览器特征）。
func V2UAPoints(ua string) (points int, kind string) {
	u := strings.ToLower(strings.TrimSpace(ua))
	if u == "" {
		return pointsUAEmpty, "ua_empty"
	}
	if containsAny(u, v2ClientKeywords) {
		return 0, ""
	}
	if containsAny(u, v2ScriptKeywords) {
		return pointsUAScript, "ua_script"
	}
	if strings.Contains(u, "mozilla/") {
		return pointsUABrowser, "ua_browser"
	}
	return pointsUAUnknown, "ua_unknown"
}

var v2ClientKeywords = []string{
	"clash", "mihomo", "stash", "surge", "shadowrocket", "quantumult", "loon", "surfboard",
	"v2ray", "v2box", "sing-box", "singbox", "hiddify", "nekobox", "nekoray", "karing",
	"streisand", "flclash", "verge", "openclash", "passwall", "happ", "koala", "pharos",
	"anx", "sfa/", "sfi/", "sft/", "sfm/", "hutao", "meta/", "nextin", "oixcloud",
	"husi", "hysteria", "sparkle", "anywhere", "kitsunebi", "potatso", "rocket",
}

var v2ScriptKeywords = []string{
	"curl/", "libcurl", "wget", "python", "httpx", "aiohttp", "requests", "urllib",
	"go-http-client", "java/", "libwww", "httpclient", "apache-httpclient",
	"node-fetch", "axios", "undici", "got (", "superagent", "php/", "guzzle",
	"scrapy", "postman", "insomnia", "httpie", "ruby", "perl", "powershell",
	"winhttp", "mechanize", "headless", "selenium", "playwright", "puppeteer",
	"phantomjs", "masscan", "zgrab", "nmap", "nuclei", "sqlmap",
}

// EvalBatchV2 批量评估全部账号：先建立全站共用出口与跨账号云段协同视图（Patch R1-C），再逐号三轨评分。
func EvalBatchV2(now time.Time, accounts []V2AccountInput, cfg V2Config) []V2Verdict {
	if cfg.SharedExitMinUsers <= 0 {
		cfg = DefaultV2Config()
	}
	ipUsers := make(map[string]map[string]struct{}, 1024)
	cloudNetAccts := make(map[string]map[string]struct{}, 512)

	for _, a := range accounts {
		if a.Usage.IsResellerOwner {
			continue
		}
		isMicroOrScriptAcct := a.Usage.Total30dGB < cfg.MicroUsageGBThreshold
		for _, f := range a.Fetches {
			if f.IPKey != "" {
				m := ipUsers[f.IPKey]
				if m == nil {
					m = map[string]struct{}{}
					ipUsers[f.IPKey] = m
				}
				m[a.AccountID] = struct{}{}
			}
			// Patch R1-C：统计跨账号同云段/小众非住宅网段的协同脚本或零流量拉取
			_, uaKind := V2UAPoints(f.UA)
			isScript := uaKind == "ua_script" || uaKind == "ua_empty"
			if !f.Own && !f.SharedExit && (isScript || isMicroOrScriptAcct) {
				isCloudLike := f.Class.Kind == ipintel.KindDatacenter || f.IsV6 || f.InsiderSrc || f.InsiderNet || (f.Class.Kind == ipintel.KindUnknown && !f.Class.Domestic)
				nk := f.NetKey
				if nk == "" {
					nk = f.IPKey
				}
				if nk != "" && isCloudLike && (f.SharedUsers < cfg.SharedExitMinUsers) {
					m := cloudNetAccts[nk]
					if m == nil {
						m = map[string]struct{}{}
						cloudNetAccts[nk] = m
					}
					m[a.AccountID] = struct{}{}
				}
			}
		}
	}

	out := make([]V2Verdict, 0, len(accounts))
	for _, a := range accounts {
		copied := a
		if len(a.Fetches) > 0 {
			copied.Fetches = make([]V2FetchObs, len(a.Fetches))
			copy(copied.Fetches, a.Fetches)
		}
		var peers []string
		peerSeen := map[string]struct{}{}
		for i := range copied.Fetches {
			f := &copied.Fetches[i]
			if n := len(ipUsers[f.IPKey]); n > f.SharedUsers {
				f.SharedUsers = n
			}
			if !f.Own && f.SharedUsers >= cfg.SharedExitMinUsers {
				f.SharedExit = true
			}
			nk := f.NetKey
			if nk == "" {
				nk = f.IPKey
			}
			if !f.Own && !f.SharedExit && len(cloudNetAccts[nk]) >= cfg.CloudClusterMinAccounts {
				_, uaKind := V2UAPoints(f.UA)
				if uaKind == "ua_script" || uaKind == "ua_empty" || copied.Usage.Total30dGB < cfg.MicroUsageGBThreshold {
					for id := range cloudNetAccts[nk] {
						if id != copied.AccountID {
							if _, dup := peerSeen[id]; !dup {
								peerSeen[id] = struct{}{}
								peers = append(peers, id)
							}
						}
					}
				}
			}
		}
		sort.Strings(peers)
		out = append(out, evalOneV2(now, copied, peers, cfg))
	}
	return out
}

// EvalAccountV2 对单个账号执行 Guard v2 评估（无批内同行信息时仍独立可用）。
func EvalAccountV2(now time.Time, a V2AccountInput, cfg V2Config) V2Verdict {
	if cfg.SharedExitMinUsers <= 0 {
		cfg = DefaultV2Config()
	}
	return evalOneV2(now, a, nil, cfg)
}

func evalOneV2(now time.Time, a V2AccountInput, cloudPeers []string, cfg V2Config) V2Verdict {
	v := V2Verdict{
		AccountID:       a.AccountID,
		IsResellerOwner: a.Usage.IsResellerOwner,
		Disposition:     V2DispositionNone,
		PrimaryTrack:    "",
	}
	if a.Usage.IsResellerOwner {
		v.Evidence = V2EvidenceChain{
			Usage30dGB:      a.Usage.Total30dGB,
			Usage7dGB:       a.Usage.Recent7dGB,
			ActiveUsageDays: a.Usage.ActiveDays,
			Summary:         "分销商主账号按各下游订阅隔离评测，不在此合并成个人账号风控。",
		}
		return v
	}

	ev := &v.Evidence
	ev.Usage30dGB = a.Usage.Total30dGB
	ev.Usage7dGB = a.Usage.Recent7dGB
	ev.ActiveUsageDays = a.Usage.ActiveDays
	ev.CleanResMobNets = a.Node.CleanResMobNets
	ev.DomesticProvinces = append([]string(nil), a.Node.Provinces...)
	ev.ScannerSuppressedShared = a.Node.ScannerSuppressedCount > 0 && a.Node.DedicatedScannerEvents == 0
	ev.CloudClusterPeers = cloudPeers
	if a.Node.TotalEvents > 0 {
		ev.DstCheckRatio = float64(a.Node.CheckOnlyCount) / float64(a.Node.TotalEvents)
	}

	fetches := make([]V2FetchObs, len(a.Fetches))
	copy(fetches, a.Fetches)
	sort.SliceStable(fetches, func(i, j int) bool { return fetches[i].At.Before(fetches[j].At) })

	var okPulls, cleanPulls, recent7dOK, revCleanPulls []V2FetchObs
	cleanNets7d := map[string]struct{}{}
	cleanFamilies := map[string]struct{}{}
	revokedNets := map[string]struct{}{}
	okAllNets := map[string]struct{}{}
	okClientFPs := map[string]struct{}{}
	cutoff7d := now.Add(-7 * 24 * time.Hour)

	var scriptPulls, emptyUAHits, browserDCHits int
	var ownZeroSharedOK int
	for _, f := range fetches {
		ev.TotalFetches++
		if f.InsiderSrc {
			ev.InsiderExactHits++
		}
		if f.InsiderNet {
			ev.InsiderNetHits++
		}
		if f.Blacklist {
			ev.BlacklistHits++
		}
		uaPts, uaKind := V2UAPoints(f.UA)
		switch uaKind {
		case "ua_script":
			scriptPulls++
			ev.ScriptUAHits++
		case "ua_empty":
			emptyUAHits++
		}
		isOK := f.Result == "" || f.Result == "ok" || f.Result == "expired"
		isShared := f.SharedExit || (!f.Own && f.SharedUsers >= cfg.SharedExitMinUsers)
		if f.Result == "revoked" {
			ev.RevokedFetches++
			nk := netKeyOrIP(f)
			if !f.Own && !isShared && nk != "" {
				revokedNets[nk] = struct{}{}
				revCleanPulls = append(revCleanPulls, f)
			}
			continue
		}
		if !isOK {
			continue
		}
		ev.OKFetches++
		okPulls = append(okPulls, f)
		if nk := netKeyOrIP(f); !isShared && nk != "" {
			okAllNets[nk] = struct{}{}
		}
		if fp := v2ClientFingerprint(f.UA); fp != "" {
			okClientFPs[fp] = struct{}{}
		}
		if !f.At.Before(cutoff7d) {
			recent7dOK = append(recent7dOK, f)
		}
		if uaPts == pointsUABrowser && IsProxyOrDCLike(f.Class, false, false) && !f.Own {
			browserDCHits++
		}
		if f.Own {
			ev.ExcludedOwnFetches++
			ownZeroSharedOK++
			continue
		}
		if isShared {
			ev.ExcludedSharedFetches++
			continue
		}
		ev.CleanDirectFetches++
		cleanPulls = append(cleanPulls, f)
		nk := netKeyOrIP(f)
		if nk != "" {
			cleanNets7d[nk] = struct{}{}
		}
		fam := strings.ToLower(strings.TrimSpace(f.Family))
		if fam != "" && fam != "unknown" && fam != "none" && fam != "other" {
			cleanFamilies[fam] = struct{}{}
		}
	}
	for _, p := range a.PanelIPs {
		if p.InsiderSrc {
			ev.InsiderExactHits++
		}
		if p.InsiderNet {
			ev.InsiderNetHits++
		}
		if p.Blacklist && !p.Own {
			ev.BlacklistHits++
		}
	}

	ev.CleanNets7d = len(cleanNets7d)
	ev.CleanClientFamilies = sortedKeys(cleanFamilies)

	// 24h 滑动窗口统计：仅基于干净直连且去重后的网段键，杜绝 IPv6 扩展和自有出口虚高
	maxNets24h, maxASNs24h := 0, 0
	lo := 0
	netCnt, asnCnt := map[string]int{}, map[uint32]int{}
	for hi := range cleanPulls {
		nk := netKeyOrIP(cleanPulls[hi])
		if nk != "" {
			netCnt[nk]++
		}
		if asn := cleanPulls[hi].Class.ASN; asn != 0 {
			asnCnt[asn]++
		}
		for cleanPulls[hi].At.Sub(cleanPulls[lo].At) > 24*time.Hour {
			onk := netKeyOrIP(cleanPulls[lo])
			if onk != "" {
				if netCnt[onk]--; netCnt[onk] == 0 {
					delete(netCnt, onk)
				}
			}
			if asn := cleanPulls[lo].Class.ASN; asn != 0 {
				if asnCnt[asn]--; asnCnt[asn] == 0 {
					delete(asnCnt, asn)
				}
			}
			lo++
		}
		maxNets24h = max(maxNets24h, len(netCnt))
		maxASNs24h = max(maxASNs24h, len(asnCnt))
	}
	ev.CleanNets24h = maxNets24h
	ev.CleanASNs24h = maxASNs24h

	// 干净物理跨国并发：仅在两端均非 Own、非 SharedExit、非高中把握机房/Tor 时计入
	crossClean := 0
	for i := 1; i < len(cleanPulls); i++ {
		p, c := cleanPulls[i-1], cleanPulls[i]
		if c.At.Sub(p.At) > 10*time.Minute {
			continue
		}
		pc, cc := p.Class.Country, c.Class.Country
		if pc == "" || cc == "" || pc == cc {
			continue
		}
		if IsProxyOrDCLike(p.Class, false, false) || IsProxyOrDCLike(c.Class, false, false) {
			continue
		}
		crossClean++
	}
	ev.CleanCrossCountry10m = crossClean

	// 拉取时间跨度与速率（避免 3~5 次初始配置拉取产生虚假高频日速率）
	pullRatePerDay := 0.0
	if len(okPulls) >= 15 {
		spanH := okPulls[len(okPulls)-1].At.Sub(okPulls[0].At).Hours()
		if spanH >= 1 {
			pullRatePerDay = float64(len(okPulls)) / (spanH / 24.0)
		} else {
			pullRatePerDay = float64(len(okPulls)) * 24.0
		}
	}

	// 计算是否触发真实使用阻尼（Patch R1-B：同时核验近 7 天真实流量与多天消费，防首日假刷流量绕过）
	realUsageDamped := a.Usage.Total30dGB >= cfg.DampingMin30dGB &&
		a.Usage.Recent7dGB >= cfg.DampingMin7dGB &&
		a.Usage.ActiveDays >= cfg.DampingMinActiveDays &&
		(a.Node.CleanResMobNets >= 1 || a.Node.NonCheckCount >= 5)
	ev.RealUsageDamped = realUsageDamped

	// 簇内去重记分器：同一 (track, family) 只取最高一条分值，严禁叠分
	bestByFamily := map[string]V2Atom{}
	recordAtom := func(track, family, code string, pts int, detail string) {
		if pts <= 0 {
			return
		}
		key := track + "|" + family
		cur, ok := bestByFamily[key]
		if !ok || pts > cur.Points {
			bestByFamily[key] = V2Atom{Track: track, Family: family, Code: code, Points: pts, Detail: detail}
		}
	}

	// ============================================================
	// 轨一：TrackLeak（内鬼 / 订阅泄露 / 自动化采集）
	// ============================================================
	// C1: 风险情报命中（guard_insiders 与 blacklist，随真实活跃度减重）
	switch {
	case ev.InsiderExactHits > 0:
		pts := 60
		if a.Usage.Total30dGB < cfg.MicroUsageGBThreshold && ev.InsiderExactHits >= 2 {
			pts = 75
		} else if a.Usage.Total30dGB < cfg.LowUsageGBThreshold {
			pts = 65
		}
		recordAtom(TrackLeak, FamilyLeakIntel, "insider_intel_exact", pts, fmt.Sprintf("命中内鬼风险库精确地址 %d 次", ev.InsiderExactHits))
	case ev.InsiderNetHits > 0:
		recordAtom(TrackLeak, FamilyLeakIntel, "insider_intel_net", 40, fmt.Sprintf("命中内鬼风险库同网段 %d 次", ev.InsiderNetHits))
	case ev.BlacklistHits > 0:
		pts := 20
		if a.Usage.Total30dGB < cfg.LowUsageGBThreshold || ev.BlacklistHits >= 2 {
			pts = 40
		}
		if realUsageDamped && ev.BlacklistHits <= 4 {
			pts = 15 // 有持续多天真流量：孤立/少数黑名单拉取仅作弱提示（防重度付费用户被误杀）
		}
		recordAtom(TrackLeak, FamilyLeakIntel, "blacklist_fetch_hit", pts, fmt.Sprintf("命中风险拒绝库来源 %d 次（30d %.2f GB）", ev.BlacklistHits, a.Usage.Total30dGB))
	}

	// C2: 自动化脚本 / 无头浏览器采集 + 低流量背离
	switch {
	case scriptPulls >= 2 || (scriptPulls >= 1 && a.Usage.Total30dGB < cfg.MicroUsageGBThreshold):
		pts := 40
		if scriptPulls >= 3 || a.Usage.Total30dGB < cfg.MicroUsageGBThreshold {
			pts = 45
		}
		recordAtom(TrackLeak, FamilyPullOrigin, "script_ua_fetch", pts, fmt.Sprintf("脚本/CLI 客户端拉取 %d 次", scriptPulls))
	case browserDCHits >= 3:
		recordAtom(TrackLeak, FamilyPullOrigin, "browser_dc_fetch", 35, fmt.Sprintf("非自有云/机房浏览器拉取 %d 次", browserDCHits))
	case emptyUAHits >= 3 && a.Usage.Total30dGB < cfg.LowUsageGBThreshold:
		recordAtom(TrackLeak, FamilyPullOrigin, "empty_ua_low_usage", 30, fmt.Sprintf("空 UA 伴随低流量拉取 %d 次", emptyUAHits))
	}

	// C3: 拉流比背离（仅当存在拉取或高换链记录时判定，绝不误伤付费未激活 0 拉取用户）
	hasPullActivity := ev.OKFetches+ev.RevokedFetches >= 3
	switch {
	case hasPullActivity && a.Usage.Total30dGB < cfg.MicroUsageGBThreshold && ev.CleanDirectFetches == 0 && ownZeroSharedOK >= 10:
		// Patch R1-A：纯通过自有出口频繁刷新却长期零真实流量 → 送无损观察组验证，不直接断网
		recordAtom(TrackLeak, FamilyTopology, "own_only_zero_usage_pull", 60, fmt.Sprintf("近全部拉取走自有出口（%d 次）但 30d 流量 %.3f GB", ownZeroSharedOK, a.Usage.Total30dGB))
	case hasPullActivity && a.Usage.Total30dGB < cfg.MicroUsageGBThreshold && a.Node.TotalEvents == 0 && (ev.OKFetches >= 20 || (ev.OKFetches >= 8 && (pullRatePerDay >= 3 || ev.CleanNets24h >= 4)) || scriptPulls > 0):
		pts := 45
		if ev.OKFetches >= 30 || ev.CleanNets7d >= 6 || pullRatePerDay >= 10 {
			pts = 55
		}
		recordAtom(TrackLeak, FamilyTopology, "micro_usage_active_fetch", pts, fmt.Sprintf("极低流量 %.3f GB 且活跃拉取（%d 次 / %d 净网段）", a.Usage.Total30dGB, ev.OKFetches, ev.CleanNets7d))
	case hasPullActivity && a.Usage.Total30dGB < cfg.LowUsageGBThreshold && a.Node.TotalEvents == 0 && (ev.CleanNets7d >= 8 || len(revokedNets) >= 3 || ev.RevokedFetches >= 10 || (ev.OKFetches >= 15 && pullRatePerDay >= 20)):
		pts := 45
		if ev.CleanNets7d >= 12 {
			pts = 55
		}
		recordAtom(TrackLeak, FamilyTopology, "low_usage_pull_divergence", pts, fmt.Sprintf("低流量 %.2f GB、无节点消费却有多源/失效拉取（净网段 %d / revoked %d）", a.Usage.Total30dGB, ev.CleanNets7d, ev.RevokedFetches))
	case hasPullActivity && a.Usage.Total30dGB >= cfg.MicroUsageGBThreshold && a.Usage.Recent7dGB < cfg.StaleUsage7dGBThreshold && len(recent7dOK) >= 10 && a.Usage.ActiveDays <= 2:
		// Patch R1-B：首日注水后静默爬取
		recordAtom(TrackLeak, FamilyTopology, "stale_usage_pull", 45, fmt.Sprintf("仅消费 %d 天、近 7 天 %.3f GB 却仍拉取 %d 次", a.Usage.ActiveDays, a.Usage.Recent7dGB, len(recent7dOK)))
	case a.Node.TotalEvents >= 50 && a.Node.NonCheckCount == 0 && a.Usage.Total30dGB < 0.5 && ev.CleanNets7d >= 6:
		// Patch R2-A：仅 gstatic 连通性探测伪装活跃（配合低总流量，防止采样截断误伤）
		recordAtom(TrackLeak, FamilyTopology, "probe_only_node_traffic", 40, fmt.Sprintf("节点访问 %d 条全为连通性测活且真实流量仅 %.2f GB", a.Node.TotalEvents, a.Usage.Total30dGB))
	case a.Node.ForeignPaidIdle48h:
		recordAtom(TrackLeak, FamilyTopology, "foreign_paid_idle_48h", 35, "境外注册付费满 48 小时无正常拉取与使用")
	}

	// C4: Patch R1-C 跨账号云端/脚本同源簇
	if len(cloudPeers) > 0 && a.Usage.Total30dGB < cfg.LowUsageGBThreshold {
		recordAtom(TrackLeak, FamilyProbeCluster, "coordinated_cloud_cluster", 45, fmt.Sprintf("与 %d 个账号共享异常非自有云段/脚本拉取来源", len(cloudPeers)))
	}

	// C5: 换链后旧链接遭异端陌生网段持续拉取（与已有拓扑/来源簇正交：剔除自有、共用与本人 ok 重合网段及同客户端漫游）
	revSummary := summarizeRevokedPulls(okAllNets, okClientFPs, revCleanPulls)
	ev.ForeignRevokedNets = revSummary.ForeignNets
	ev.RevokedOverlapNets = revSummary.OverlapNets
	ev.ForeignRevokedDays = revSummary.ForeignDays
	ev.ForeignRevokedPulls = revSummary.ForeignPulls
	if revSummary.Triggered {
		recordAtom(TrackLeak, FamilyRevokedLeak, "revoked_link_foreign_pull", 40, fmt.Sprintf("旧链接失效后在 %d 天内遭 %d 个陌生非本人网段拉取 %d 次（重合网段 %d，不同客户端网段 %d）", revSummary.ForeignDays, revSummary.ForeignNets, revSummary.ForeignPulls, revSummary.OverlapNets, revSummary.MismatchNets))
	}

	// ============================================================
	// 轨二：TrackAbuse（独占节点扫描 / 恶意破坏）
	// ============================================================
	if a.Node.DedicatedScannerEvents >= 3 {
		recordAtom(TrackAbuse, FamilyProbeCluster, "dedicated_node_scanner", 65, fmt.Sprintf("独占非共享来源命中节点扫描事件 %d 次", a.Node.DedicatedScannerEvents))
	}
	if a.Usage.Total30dGB < cfg.MicroUsageGBThreshold && a.Node.DedicatedScannerEvents > 0 {
		recordAtom(TrackAbuse, FamilyLeakIntel, "zero_use_scanner_activity", 30, "几乎零流量并伴随独占节点探测")
	}

	// ============================================================
	// 轨三：TrackResell（家庭合用 vs 商业倒卖）
	// ============================================================
	// 只在「非低流量内鬼特征」或存在真实较高使用量时区分合用/倒卖；纯低流漏泄不混入倒卖惩罚
	switch {
	case ev.CleanNets24h >= 10 && ev.CleanASNs24h >= 4:
		recordAtom(TrackResell, FamilyPullOrigin, "clean_concurrent_resell_24h", 45, fmt.Sprintf("24h 内干净直连 %d 网段 / %d AS", ev.CleanNets24h, ev.CleanASNs24h))
	case ev.CleanNets24h >= 12:
		recordAtom(TrackResell, FamilyPullOrigin, "clean_concurrent_nets_high", 40, fmt.Sprintf("24h 内干净直连 %d 个不同网段", ev.CleanNets24h))
	case (ev.CleanNets24h >= 7 && ev.CleanCrossCountry10m >= 2) || ev.CleanNets7d >= 16:
		recordAtom(TrackResell, FamilyPullOrigin, "clean_spread_elevated", 25, fmt.Sprintf("干净直连 24h %d 网段 / 7d %d 网段", ev.CleanNets24h, ev.CleanNets7d))
	case ev.CleanNets24h >= 5 || ev.CleanNets7d >= 10:
		recordAtom(TrackResell, FamilyPullOrigin, "clean_spread_moderate", 15, fmt.Sprintf("干净直连 24h %d 网段 / 7d %d 网段", ev.CleanNets24h, ev.CleanNets7d))
	}

	if len(ev.CleanClientFamilies) >= 4 {
		recordAtom(TrackResell, FamilyLeakIntel, "multi_client_clean", 15, fmt.Sprintf("干净拉取含 %d 类客户端", len(ev.CleanClientFamilies)))
	}

	switch {
	case a.Node.MaxResMobNetsPerDay >= 6 || (a.Node.CleanResMobNets >= 8 && a.Node.DomesticProvinces >= 4):
		recordAtom(TrackResell, FamilyTopology, "node_multi_region_resell", 50, fmt.Sprintf("节点同日峰值 %d 个家宽/移动网段、跨 %d 省", a.Node.MaxResMobNetsPerDay, a.Node.DomesticProvinces))
	case a.Node.MaxResMobNetsPerDay >= 4 || (a.Node.CleanResMobNets >= 5 && a.Node.DomesticProvinces >= 3):
		recordAtom(TrackResell, FamilyTopology, "node_co_use_elevated", 35, fmt.Sprintf("节点 %d 个家宽/移动网段、跨 %d 省（可能多端合用）", a.Node.CleanResMobNets, a.Node.DomesticProvinces))
	case a.Node.DomesticProvinces >= 2 || a.Node.CleanResMobNets >= 3:
		recordAtom(TrackResell, FamilyTopology, "node_co_use_normal", 15, fmt.Sprintf("节点 %d 个家宽/移动网段、%d 省", a.Node.CleanResMobNets, a.Node.DomesticProvinces))
	}

	// 汇总各轨分值（跨簇求和，簇内已严格去重）
	keys := make([]string, 0, len(bestByFamily))
	for k := range bestByFamily {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	leakFamilies, resellFamilies, abuseFamilies := 0, 0, 0
	for _, k := range keys {
		at := bestByFamily[k]
		v.Atoms = append(v.Atoms, at)
		switch at.Track {
		case TrackLeak:
			v.Scores.Leak += at.Points
			leakFamilies++
		case TrackAbuse:
			v.Scores.Abuse += at.Points
			abuseFamilies++
		case TrackResell:
			v.Scores.Resell += at.Points
			resellFamilies++
		}
	}

	// 真实使用阻尼微调：仅针对未直接实锤脚本或内鬼库单点精确匹配的模糊外泄分
	if realUsageDamped && ev.InsiderExactHits == 0 && scriptPulls == 0 && len(cloudPeers) == 0 && v.Scores.Leak > 0 {
		v.Scores.Leak = max(0, v.Scores.Leak-25)
	}
	// 如果已具备明显真用户持续活跃 + 仅少网段代理切换（常见于“出差/合用挂代理”），封顶 Leak 防止误入内鬼
	if realUsageDamped && ev.InsiderExactHits == 0 && scriptPulls == 0 && v.Scores.Leak > 30 {
		v.Scores.Leak = 30
	}

	v.Scores.Leak = min(100, v.Scores.Leak)
	v.Scores.Abuse = min(100, v.Scores.Abuse)
	v.Scores.Resell = min(100, v.Scores.Resell)
	v.MaxScore = max(v.Scores.Leak, max(v.Scores.Abuse, v.Scores.Resell))

	// 多轨决策收敛（按用户拍板方案A：watch_group 先进人工审核清单由人点确认才入组；co_use_watch 只提醒引导加购额度不当内鬼；大流量偶发黑名单仅留档）
	switch {
	case v.Scores.Leak >= cfg.LeakInsiderThreshold && (leakFamilies >= 2 || ev.InsiderExactHits > 0):
		v.PrimaryTrack = TrackLeak
		v.Disposition = V2DispositionInsiderCandidate
		v.CompatVerdict = VerdictWouldBan
		v.ManualReviewRequired = true
		v.Strong = true
	case v.Scores.Abuse >= cfg.AbuseBlockThreshold && abuseFamilies >= 1:
		v.PrimaryTrack = TrackAbuse
		v.Disposition = V2DispositionAbuseBlock
		v.CompatVerdict = VerdictWouldBan
		v.ManualReviewRequired = true
		v.Strong = true
	case v.Scores.Resell >= cfg.ResellActionThreshold && resellFamilies >= 2 && !realUsageDamped:
		v.PrimaryTrack = TrackResell
		v.Disposition = V2DispositionResellAction
		v.CompatVerdict = VerdictWouldBan
		v.ManualReviewRequired = true
		v.Strong = true
	case v.Scores.Leak >= cfg.LeakWatchGroupThreshold:
		v.PrimaryTrack = TrackLeak
		v.Disposition = V2DispositionWatchGroup
		v.CompatVerdict = VerdictWatch
		v.ManualReviewRequired = true
	case v.Scores.Resell >= cfg.ResellCoUseThreshold:
		v.PrimaryTrack = TrackResell
		v.Disposition = V2DispositionCoUseWatch
		v.CompatVerdict = VerdictWatch
	case v.MaxScore >= cfg.ObserveThreshold:
		v.PrimaryTrack = dominantTrack(v.Scores)
		v.Disposition = V2DispositionObserve
		v.CompatVerdict = ""
	default:
		v.Disposition = V2DispositionNone
		v.CompatVerdict = ""
	}

	// 特例校准：若用户既非内鬼，仅是真实活跃且存在多设备合用，把过高 ResellScore >= ActionThreshold 但实际只有 <= 2 省且 <= 3 个干净家宽的子网收敛到 co_use_watch
	if v.Disposition == V2DispositionResellAction && a.Node.DomesticProvinces <= 2 && a.Node.CleanResMobNets <= 3 && ev.CleanNets24h < 10 {
		v.Disposition = V2DispositionCoUseWatch
		v.CompatVerdict = VerdictWatch
		v.ManualReviewRequired = false
		v.Strong = false
	}

	// 大流量真实用户偶发命中黑名单：仅在 Evidence/Atoms 只读留档，不弹窗、不处置
	if realUsageDamped && ev.BlacklistHits > 0 && ev.BlacklistHits <= 4 &&
		ev.InsiderExactHits == 0 && scriptPulls == 0 && len(cloudPeers) == 0 && v.Disposition == V2DispositionNone {
		v.ArchiveOnlyNote = fmt.Sprintf("高活跃真实消费用户偶发命中黑名单 %d 次：仅留档，不弹窗不处置", ev.BlacklistHits)
	}

	ev.Summary = buildV2Summary(v)
	return v
}

func netKeyOrIP(f V2FetchObs) string {
	if f.NetKey != "" {
		return f.NetKey
	}
	return f.IPKey
}

type revokedPullSummary struct {
	ForeignNets  int
	OverlapNets  int
	ForeignDays  int
	ForeignPulls int
	MismatchNets int
	Triggered    bool
}

func v2ClientFingerprint(ua string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(ua)))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// summarizeRevokedPulls 统计剔除自有/共用出口后的 revoked 拉取，区分「他人持旧链多网段持续抓取」与「本人旧设备未更新」。
func summarizeRevokedPulls(okAllNets, okClientFPs map[string]struct{}, revCleanPulls []V2FetchObs) revokedPullSummary {
	var out revokedPullSummary
	if len(revCleanPulls) == 0 {
		return out
	}
	overlapNets := map[string]struct{}{}
	foreignNets := map[string]struct{}{}
	for _, f := range revCleanPulls {
		nk := netKeyOrIP(f)
		if nk == "" {
			continue
		}
		if _, ok := okAllNets[nk]; ok {
			overlapNets[nk] = struct{}{}
		} else {
			foreignNets[nk] = struct{}{}
		}
	}
	foreignDays := map[string]struct{}{}
	mismatchNets := map[string]struct{}{}
	for _, f := range revCleanPulls {
		nk := netKeyOrIP(f)
		if _, isForeign := foreignNets[nk]; !isForeign {
			continue
		}
		out.ForeignPulls++
		foreignDays[f.At.UTC().Format("2006-01-02")] = struct{}{}
		if fp := v2ClientFingerprint(f.UA); fp != "" {
			if _, sameOwnerClient := okClientFPs[fp]; !sameOwnerClient {
				mismatchNets[nk] = struct{}{}
			}
		}
	}
	out.ForeignNets = len(foreignNets)
	out.OverlapNets = len(overlapNets)
	out.ForeignDays = len(foreignDays)
	out.MismatchNets = len(mismatchNets)

	if out.OverlapNets == 0 && out.ForeignDays >= 2 {
		if len(okClientFPs) > 0 {
			out.Triggered = out.MismatchNets >= 3
		} else {
			out.Triggered = out.ForeignNets >= 3 && out.ForeignPulls >= 5
		}
	}
	return out
}

func dominantTrack(sc V2TrackScores) string {
	if sc.Leak >= sc.Abuse && sc.Leak >= sc.Resell {
		return TrackLeak
	}
	if sc.Abuse >= sc.Resell {
		return TrackAbuse
	}
	return TrackResell
}

func buildV2Summary(v V2Verdict) string {
	ev := v.Evidence
	revExtra := ""
	if ev.ForeignRevokedNets > 0 {
		revExtra = fmt.Sprintf("；外源吊销网段 %d（%d 天/%d 次）", ev.ForeignRevokedNets, ev.ForeignRevokedDays, ev.ForeignRevokedPulls)
	}
	return fmt.Sprintf("判定 %s（Leak=%d / Abuse=%d / Resell=%d）：总拉取 %d（剔除自有 %d、共用 %d，净直连 %d；24h净网段 %d / 7d净网段 %d%s）；30d流量 %.2fGB（7d %.2fGB，活跃 %d 天）；节点家宽网段 %d（%d 省）；阻尼=%v",
		v.Disposition, v.Scores.Leak, v.Scores.Abuse, v.Scores.Resell,
		ev.TotalFetches, ev.ExcludedOwnFetches, ev.ExcludedSharedFetches, ev.CleanDirectFetches,
		ev.CleanNets24h, ev.CleanNets7d, revExtra,
		ev.Usage30dGB, ev.Usage7dGB, ev.ActiveUsageDays,
		ev.CleanResMobNets, len(ev.DomesticProvinces), ev.RealUsageDamped)
}
