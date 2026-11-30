// Package defprofile 把一个来源在节点防御层留下的信号算成「评分 + 证据列表」（docs/node-defense/DESIGN.md 第 5 节）。
// 纯计算，不碰网络与库：输入是小时汇总行、网络归类与面板侧的佐证，输出的每一分都对应一条带编号的证据，不给黑盒结论。
// 评分只是建议，不直接处置：决策（级别、TTL、人工确认）在决策引擎里，豁免在 service 的 FilterDenyPrefixes 里。
package defprofile

import (
	"sort"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 节点上报的场景编号（与 node service 的 DefenseScenarioNames 一致；新场景只追加）。
const (
	ScenarioRealityReject  = 1
	ScenarioTLSGarbage     = 2
	ScenarioHandshakeReset = 3
	ScenarioSlowHandshake  = 4
	ScenarioProtocolJunk   = 5
	ScenarioAuthFail       = 6
	ScenarioReplayHit      = 7
	ScenarioFallbackAbuse  = 8
	ScenarioMultiPort      = 9
	ScenarioThrottled      = 10
	ScenarioSynScan        = 11
	ScenarioScannerFP      = 12
)

// REALITY 拒绝的子原因（Hour.Detail，场景 1 才有；与 pdnd/internal/reality 的 RejectDetail 一致，只追加）。
const (
	RealityDetailNotTLS  = 1 // 读不出 ClientHello：非 TLS、截断、超时
	RealityDetailVersion = 2 // 协商出的版本不是 TLS 1.3
	RealityDetailSNI     = 3 // SNI 不在 server_names 里
)

// NoPanelData 表示面板侧没有能查到这个来源的登录佐证（IPv6 /64 来源、没装配、查失败）。
const NoPanelData = -1

// Hour 是一个来源在一个小时、一台服务器、一个场景（与子原因）下的汇总（node_defense_hourly 的一行，入站已合并）。
type Hour struct {
	Start         time.Time
	Server        string
	Scenario      int
	Count         int64
	MaxLevel      int
	Authenticated bool
	// 源端口规律摘要（DEF-308）：相邻两次连接的比较对数、端口相同的对数、端口只大了 1～4 的对数。旧节点不报，三项为 0。
	PortPairs, PortSame, PortSeq int64
	// Detail 是场景的子原因（目前只有 REALITY 拒绝细分，见 RealityDetail*），0 = 没细分或旧节点。
	Detail int
	// DistinctCredentials 是这一小时里单个上报窗口见过的最多不同凭据数（认证失败场景），0 = 旧节点没报。
	DistinctCredentials int64
}

// Input 是画像的输入。Hours 不要求有序。
type Input struct {
	Hours []Hour
	// Inbounds 是最近几天这个来源碰过的不同入站数；未知填 0。
	Inbounds int
	Class    ipintel.Class
	// PanelAccounts 是最近 30 天从这个地址登录过面板的不同账号数；没有数据填 NoPanelData。
	PanelAccounts int
}

// Features 是从信号里提取的特征。
type Features struct {
	ActiveHours   int
	ActiveDays    int
	Streak        int // 最长连续活跃小时数
	PeakPerHour   int64
	MeanPerHour   float64 // 活跃小时的平均
	TotalEvents   int64
	Servers       int
	Inbounds      int
	Scenarios     []int // 升序、去重
	MaxLevel      int
	AuthHours     int
	HourOfDayUsed int // 一天 24 个钟点里有多少个出现过活动（UTC）
	// 窗口内累计的源端口比较：对数、相同的对数、顺序递增的对数。
	PortPairs, PortSame, PortSeq int64
	// AuthFailEvents 是认证失败的事件数；CredentialsMax 是单个上报窗口里见过的最多不同凭据数（0 = 节点没报）。
	AuthFailEvents int64
	CredentialsMax int64
	// RealityNotTLS 是「根本不是 TLS 1.3 客户端」的 REALITY 拒绝数（读不出 ClientHello 或版本不对），RealitySNI 是 SNI 不对的拒绝数。
	RealityNotTLS, RealitySNI int64
}

// Evidence 是评分的一条依据。Points 为负表示降低风险。
type Evidence struct {
	Code   string
	Points int
	// Detail 是依据的具体数值，给后台展示（不含来源地址）。
	Detail string
}

// Band 是评分的建议档（仅建议）。
type Band string

const (
	BandLow      Band = "low"      // 不用管
	BandWatch    Band = "watch"    // 持续观察
	BandElevated Band = "elevated" // 值得降级 / 拖延
	BandHigh     Band = "high"     // 高风险，可进入临时封禁的候选
	BandSevere   Band = "severe"   // 几乎可以确定是扫描 / 爆破
)

// Result 是画像结果。
type Result struct {
	Score    int // 0–100
	Band     Band
	Features Features
	Evidence []Evidence
}

// BandOf 把评分映射到建议档。
func BandOf(score int) Band {
	switch {
	case score >= 80:
		return BandSevere
	case score >= 60:
		return BandHigh
	case score >= 40:
		return BandElevated
	case score >= 20:
		return BandWatch
	default:
		return BandLow
	}
}

// Extract 从小时汇总里提取特征。
func Extract(hours []Hour) Features {
	var f Features
	perHour := map[int64]int64{} // 小时起点（Unix 秒）→ 事件数
	days := map[int64]bool{}
	servers := map[string]bool{}
	scen := map[int]bool{}
	authHours := map[int64]bool{}
	var tod [24]bool
	for _, h := range hours {
		if h.Count <= 0 && !h.Authenticated {
			continue
		}
		hs := h.Start.UTC().Truncate(time.Hour).Unix()
		perHour[hs] += h.Count
		days[h.Start.UTC().Truncate(24*time.Hour).Unix()] = true
		servers[h.Server] = true
		scen[h.Scenario] = true
		tod[h.Start.UTC().Hour()] = true
		if h.MaxLevel > f.MaxLevel {
			f.MaxLevel = h.MaxLevel
		}
		if h.Authenticated {
			authHours[hs] = true
		}
		f.TotalEvents += h.Count
		f.PortPairs += max(h.PortPairs, 0)
		f.PortSame += max(h.PortSame, 0)
		f.PortSeq += max(h.PortSeq, 0)
		switch h.Scenario {
		case ScenarioAuthFail:
			f.AuthFailEvents += h.Count
			f.CredentialsMax = max(f.CredentialsMax, h.DistinctCredentials)
		case ScenarioRealityReject:
			switch h.Detail {
			case RealityDetailNotTLS, RealityDetailVersion:
				f.RealityNotTLS += h.Count
			case RealityDetailSNI:
				f.RealitySNI += h.Count
			}
		}
	}
	f.ActiveHours = len(perHour)
	f.ActiveDays = len(days)
	f.Servers = len(servers)
	f.AuthHours = len(authHours)
	for n := range scen {
		f.Scenarios = append(f.Scenarios, n)
	}
	sort.Ints(f.Scenarios)
	for _, used := range tod {
		if used {
			f.HourOfDayUsed++
		}
	}
	starts := make([]int64, 0, len(perHour))
	for hs, n := range perHour {
		starts = append(starts, hs)
		if n > f.PeakPerHour {
			f.PeakPerHour = n
		}
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	run := 0
	for i, hs := range starts {
		if i > 0 && hs-starts[i-1] == 3600 {
			run++
		} else {
			run = 1
		}
		if run > f.Streak {
			f.Streak = run
		}
	}
	if f.ActiveHours > 0 {
		f.MeanPerHour = float64(f.TotalEvents) / float64(f.ActiveHours)
	}
	return f
}
