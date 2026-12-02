package defprofile

import (
	"fmt"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 评分阈值与分值集中在这里，一条依据一个常量，改动要同步测试。
const (
	maxScore = 100

	multiPortPoints = 35
	// 内核层（nft）判定的端口扫描：对没有监听的端口发 SYN 超过阈值，正常客户端不会这样。单独一项就到 severe（自动 L4 的门槛），
	// 认证成功过的来源仍有 −60，共享出口类网络仍由决策引擎拦下不自动处置。
	synScanPoints = 80
	// ClientHello 指纹命中已知扫描工具：说明对方用了 nmap 一类的工具，不说明它做了什么。单独一项只到 watch，
	// 与别的异常叠加才往上走；真实客户端的指纹在节点侧的测试里核对过不会命中。
	scannerFPPoints   = 25
	probePoints       = 10
	bruteforcePoints  = 15
	fallbackPoints    = 10
	varietyPoints     = 10
	varietyMin        = 3
	levelSeenPoints   = 10
	levelSeenMin      = 3
	roundClockPoints  = 10
	roundClockMin     = 18 // 一天里至少 18 个不同钟点有活动：人不会 24 小时连着探测
	inboundSpreadMin  = 5
	inboundSpreadPts  = 10
	nodeAuthPoints    = -60
	panelLoginPoints  = -30
	panelLoginMax     = 4 // 同一地址 5 个以上账号登录过：更像共享出口或批量注册，不当作真用户的佐证
	scannerPoints     = 30
	domesticDCHigh    = 25
	domesticDCMedium  = 15
	overseasDCHigh    = 10
	overseasDCMedium  = 5
	peakHighPerHour   = 1000
	peakMidPerHour    = 200
	peakLowPerHour    = 50
	streakLong        = 24
	streakShort       = 6
	daysLong          = 7
	daysShort         = 3
	serversMany       = 4
	serversSeveral    = 2
	peakHighPoints    = 20
	peakMidPoints     = 10
	peakLowPoints     = 5
	streakLongPoints  = 15
	streakShortPoints = 10
	daysLongPoints    = 15
	daysShortPoints   = 10
	serversManyPoints = 20
	serversSevPoints  = 10

	// 源端口规律（DEF-308）。固定端口几乎不会出现在正常客户端上（系统每次连接都换一个临时端口），门槛低一些；
	// 顺序递增在 Windows 与部分 Linux 客户端的重连里也会出现，所以要更多样本、分值更小，且只当佐证，不单独推高档位。
	portFixedMinPairs = 8
	portFixedPercent  = 80
	portFixedPoints   = 15
	portSeqMinPairs   = 20
	portSeqPercent    = 80
	portSeqPoints     = 8

	// 凭据基数（A4）：节点对认证失败按凭据的 16 位折叠哈希数不同的个数（一个窗口最多记 32 种）。
	// 换着凭据试是爆破，单独就到 watch，叠加认证失败已到 elevated；真用户只有一个凭据。
	credRotateMin    = 8
	credRotatePoints = 25
	// 只有一种凭据却反复失败：多半是过期订阅、被停的账号在重连，是运营线索不是威胁，给 0 分只留证据。
	credStaleMinEvents = 20

	// REALITY 子原因（A3）：读不出 ClientHello 或版本不是 TLS 1.3 = 对方根本不是 REALITY 客户端（扫描器直连、HTTP 探测）；
	// SNI 不对的可能是配错的客户端，分更低。两条都只当佐证，叠在 probe_traffic 上。
	realityNotTLSPoints = 10
	realitySNIPoints    = 5
)

// Profile 提取特征并评分：行为分（来自节点信号）加网络分（来自来源归类），再减去佐证（节点见过它认证成功、同地址有真用户登录过面板）。
// 总分夹在 0–100；每个加减分都有一条 Evidence，Evidence 之和（夹取前）等于总分。
func Profile(in Input) Result {
	f := Extract(in.Hours)
	f.Inbounds = in.Inbounds
	r := Result{Features: f, Evidence: []Evidence{}}
	add := func(code string, points int, format string, args ...any) {
		r.Evidence = append(r.Evidence, Evidence{Code: code, Points: points, Detail: fmt.Sprintf(format, args...)})
	}
	has := func(n int) bool {
		for _, s := range f.Scenarios {
			if s == n {
				return true
			}
		}
		return false
	}
	anyOf := func(ns ...int) bool {
		for _, n := range ns {
			if has(n) {
				return true
			}
		}
		return false
	}

	// 行为：场景
	if has(ScenarioMultiPort) {
		add("multi_port", multiPortPoints, "同一来源碰了本机多个端口")
	}
	if has(ScenarioSynScan) {
		add("syn_scan", synScanPoints, "内核层判定为端口扫描：对没有监听的端口发 SYN 超过阈值")
	}
	if has(ScenarioScannerFP) {
		add("scanner_fp", scannerFPPoints, "ClientHello 指纹与已知扫描工具（如 nmap）一致")
	}
	if anyOf(ScenarioRealityReject, ScenarioTLSGarbage, ScenarioHandshakeReset, ScenarioSlowHandshake, ScenarioProtocolJunk) {
		add("probe_traffic", probePoints, "握手异常、非协议字节或被拒绝的探测")
	}
	if anyOf(ScenarioAuthFail, ScenarioReplayHit) {
		add("auth_attack", bruteforcePoints, "认证失败或重放")
	}
	if has(ScenarioFallbackAbuse) {
		add("fallback_abuse", fallbackPoints, "滥用回落转发")
	}
	switch {
	case f.CredentialsMax >= credRotateMin:
		add("cred_rotate", credRotatePoints, "一个上报窗口里换着试了 %d 种不同的凭据，是爆破", f.CredentialsMax)
	case f.CredentialsMax == 1 && f.AuthFailEvents >= credStaleMinEvents:
		add("cred_stale", 0, "%d 次认证失败都是同一个凭据：多半是过期订阅或被停的账号在重连，不是攻击", f.AuthFailEvents)
	}
	if f.RealityNotTLS > 0 {
		add("reality_not_tls", realityNotTLSPoints, "%d 次连 REALITY 端口发的不是 TLS 1.3 握手：扫描器或 HTTP 探测直连", f.RealityNotTLS)
	}
	if f.RealitySNI > 0 {
		add("reality_sni", realitySNIPoints, "%d 次 REALITY 握手的 SNI 不在名单里", f.RealitySNI)
	}
	if len(f.Scenarios) >= varietyMin {
		add("scenario_variety", varietyPoints, "%d 种不同的异常场景", len(f.Scenarios))
	}
	if f.MaxLevel >= levelSeenMin {
		add("node_escalated", levelSeenPoints, "节点自己已把它升到 L%d", f.MaxLevel)
	}

	// 行为：速率、节奏、扩散
	switch {
	case f.PeakPerHour >= peakHighPerHour:
		add("rate_peak", peakHighPoints, "最高每小时 %d 次", f.PeakPerHour)
	case f.PeakPerHour >= peakMidPerHour:
		add("rate_peak", peakMidPoints, "最高每小时 %d 次", f.PeakPerHour)
	case f.PeakPerHour >= peakLowPerHour:
		add("rate_peak", peakLowPoints, "最高每小时 %d 次", f.PeakPerHour)
	}
	switch {
	case f.Streak >= streakLong:
		add("sustained", streakLongPoints, "连续 %d 小时都有活动", f.Streak)
	case f.Streak >= streakShort:
		add("sustained", streakShortPoints, "连续 %d 小时都有活动", f.Streak)
	}
	switch {
	case f.ActiveDays >= daysLong:
		add("recurring", daysLongPoints, "%d 天里出现过", f.ActiveDays)
	case f.ActiveDays >= daysShort:
		add("recurring", daysShortPoints, "%d 天里出现过", f.ActiveDays)
	}
	if f.HourOfDayUsed >= roundClockMin {
		add("round_the_clock", roundClockPoints, "一天里 %d 个钟点有活动，不像真人作息", f.HourOfDayUsed)
	}
	switch {
	case f.Servers >= serversMany:
		add("server_spread", serversManyPoints, "同时试探 %d 台服务器", f.Servers)
	case f.Servers >= serversSeveral:
		add("server_spread", serversSevPoints, "同时试探 %d 台服务器", f.Servers)
	}
	if f.Inbounds >= inboundSpreadMin {
		add("inbound_spread", inboundSpreadPts, "最近碰过 %d 个入站", f.Inbounds)
	}

	// 行为：源端口规律。固定与顺序互斥（固定优先）。比例用整数百分比比较，免得浮点边界。
	switch {
	case f.PortPairs >= portFixedMinPairs && f.PortSame*100 >= f.PortPairs*portFixedPercent:
		add("port_fixed", portFixedPoints, "%d 次相邻连接里有 %d 次用同一个源端口", f.PortPairs, f.PortSame)
	case f.PortPairs >= portSeqMinPairs && f.PortSeq*100 >= f.PortPairs*portSeqPercent:
		add("port_sequential", portSeqPoints, "%d 次相邻连接里有 %d 次源端口只比上一次大一点点", f.PortPairs, f.PortSeq)
	}

	// 网络
	switch c := in.Class; {
	case c.Kind == ipintel.KindScanner:
		add("net_scanner", scannerPoints, "已知研究型扫描器的网络")
	case c.Kind == ipintel.KindDatacenter && c.Domestic && c.Confidence == ipintel.ConfHigh:
		add("net_domestic_datacenter", domesticDCHigh, "国内机房 / 云网络（把握高）")
	case c.Kind == ipintel.KindDatacenter && c.Domestic:
		add("net_domestic_datacenter", domesticDCMedium, "国内机房类网络（把握中）")
	case c.Kind == ipintel.KindDatacenter && c.Confidence == ipintel.ConfHigh:
		add("net_overseas_datacenter", overseasDCHigh, "海外机房 / 云网络（把握高）")
	case c.Kind == ipintel.KindDatacenter:
		add("net_overseas_datacenter", overseasDCMedium, "海外机房类网络（把握中）")
	}

	// 佐证：节点见过它认证成功；同地址有真用户登录过面板
	if f.AuthHours > 0 {
		add("node_authenticated", nodeAuthPoints, "最近 30 天在节点上认证成功过（%d 个小时）", f.AuthHours)
	}
	if in.PanelAccounts >= 1 && in.PanelAccounts <= panelLoginMax {
		add("panel_login", panelLoginPoints, "最近 30 天有 %d 个账号从这个地址登录过面板", in.PanelAccounts)
	} else if in.PanelAccounts > panelLoginMax {
		add("panel_shared", 0, "%d 个账号从这个地址登录过面板，更像共享出口，不作为真用户的佐证", in.PanelAccounts)
	}

	total := 0
	for _, e := range r.Evidence {
		total += e.Points
	}
	r.Score = max(0, min(maxScore, total))
	r.Band = BandOf(r.Score)
	return r
}
