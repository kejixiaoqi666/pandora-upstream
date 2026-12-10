package service

import (
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// Guard v2 核心类型与配置定义。

// 处置轨与结论等级。
const (
	TrackLeak   = "leak"
	TrackAbuse  = "abuse"
	TrackResell = "resell"

	V2DispositionNone             = "none"              // 正常 / 无异常
	V2DispositionCoUseWatch       = "co_use_watch"      // 家庭/熟人合用倾向（只提醒与引导加购设备额度，不当内鬼处置）
	V2DispositionObserve          = "observe"           // 轻度异常观察
	V2DispositionWatchGroup       = "watch_group"       // 进人工审核清单，操作员点击确认后才入观察组下发唯一诱饵（不自动入组）
	V2DispositionResellAction     = "resell_action"     // 高置信商业倒卖（限流/换链/封禁候选）
	V2DispositionInsiderCandidate = "insider_candidate" // 高置信内鬼/外泄（假线路+轮换节点身份候选）
	V2DispositionAbuseBlock       = "abuse_block"       // 独占节点扫描/恶意爆破（源IP或账号阻断候选）
)

// 证据簇标识（每簇内严格封顶，禁止同一批底层事件重复计分）。
const (
	FamilyPullOrigin   = "pull_origin"
	FamilyLeakIntel    = "leak_intel"
	FamilyTopology     = "topology"
	FamilyProbeCluster = "probe_cluster"
	FamilyRevokedLeak  = "revoked_leak"
)

// V2Config 控制 Guard v2 的阈值与开关，保持纯计算可回放。
type V2Config struct {
	SharedExitMinUsers      int
	CloudClusterMinAccounts int
	DampingMin30dGB         float64
	DampingMin7dGB          float64
	DampingMinActiveDays    int
	LeakWatchGroupThreshold int
	LeakInsiderThreshold    int
	AbuseBlockThreshold     int
	ResellCoUseThreshold    int
	ResellActionThreshold   int
	ObserveThreshold        int
	MicroUsageGBThreshold   float64
	LowUsageGBThreshold     float64
	StaleUsage7dGBThreshold float64
}

// DefaultV2Config 返回 Guard v2 默认校准参数。
func DefaultV2Config() V2Config {
	return V2Config{
		SharedExitMinUsers:      8,
		CloudClusterMinAccounts: 2,
		DampingMin30dGB:         5.0,
		DampingMin7dGB:          0.5,
		DampingMinActiveDays:    5,
		LeakWatchGroupThreshold: 55,
		LeakInsiderThreshold:    75,
		AbuseBlockThreshold:     60,
		ResellCoUseThreshold:    45,
		ResellActionThreshold:   70,
		ObserveThreshold:        35,
		MicroUsageGBThreshold:   0.25,
		LowUsageGBThreshold:     1.5,
		StaleUsage7dGBThreshold: 0.05,
	}
}

// V2FetchObs 表示一条标准化后的订阅拉取观测。
type V2FetchObs struct {
	At          time.Time
	IPKey       string // 去敏地址或原地址
	NetKey      string // 规范网段键（v4 /24 或 v6 /64|/48 或去敏 net）
	IsV6        bool
	UA          string
	Family      string
	Result      string // ok / expired / revoked / rate_limited / error
	Own         bool
	SharedExit  bool
	SharedUsers int
	Blacklist   bool
	InsiderSrc  bool
	InsiderNet  bool
	Class       ipintel.Class
}

// V2PanelIP 表示面板/审计端出现过的来源汇总。
type V2PanelIP struct {
	IPKey       string
	NetKey      string
	Own         bool
	Blacklist   bool
	InsiderSrc  bool
	InsiderNet  bool
	SharedUsers int
	Class       ipintel.Class
	Registered  bool
	Count       int
}

// V2UsageStats 表示账号时间序列使用摘要（同时覆盖 30d 与 7d 防首日注水绕过）。
type V2UsageStats struct {
	Total30dGB         float64
	Recent7dGB         float64
	ActiveDays         int
	Recent7dActiveDays int
	MaxDayGB           float64
	SubAgeHours        float64
	HasActiveSub       bool
	IsResellerOwner    bool
}

// V2NodeAccessSummary 表示节点访问与防御侧清洗后的拓扑事实。
type V2NodeAccessSummary struct {
	TotalEvents            int
	CleanResMobNets        int // 排除机房/中转/自有出口后的家宽或移动子网数
	MaxResMobNetsPerDay    int
	DomesticProvinces      int
	Provinces              []string
	CheckOnlyCount         int // 仅 gstatic/连通性检测事件数
	NonCheckCount          int // 真实业务目标访问数
	DistinctRealDsts       int // 非测活真实目标站基数（Patch R2-A）
	DedicatedScannerEvents int64
	ScannerSuppressedCount int // 因命中自有或共用出口而被抑制的扫描关联条数
	HasLoginActivity7d     bool
	ForeignPaidIdle48h     bool
	LinkCopiedOrRotated    int
}

// V2AccountInput 是单个账号进入 Guard v2 的完整脱敏输入。
type V2AccountInput struct {
	AccountID         string
	Fetches           []V2FetchObs
	FetchSources7dRaw int // 可选原始7天去重来源数（辅助记录，不直接代替干净数）
	PanelIPs          []V2PanelIP
	Usage             V2UsageStats
	Node              V2NodeAccessSummary
}

// V2TrackScores 保存三维正交风险分。
type V2TrackScores struct {
	Leak   int `json:"leak"`
	Abuse  int `json:"abuse"`
	Resell int `json:"resell"`
}

// V2Atom 记录一条去重后的原子证据。
type V2Atom struct {
	Track  string `json:"track"`
	Family string `json:"family"`
	Code   string `json:"code"`
	Points int    `json:"points"`
	Detail string `json:"detail"`
}

// V2EvidenceChain 提供给人工复核与审计的可解释上下文。
type V2EvidenceChain struct {
	TotalFetches            int      `json:"total_fetches"`
	OKFetches               int      `json:"ok_fetches"`
	RevokedFetches          int      `json:"revoked_fetches"`
	ForeignRevokedNets      int      `json:"foreign_revoked_nets"`
	RevokedOverlapNets      int      `json:"revoked_overlap_nets"`
	ForeignRevokedDays      int      `json:"foreign_revoked_days"`
	ForeignRevokedPulls     int      `json:"foreign_revoked_pulls"`
	ExcludedOwnFetches      int      `json:"excluded_own_fetches"`
	ExcludedSharedFetches   int      `json:"excluded_shared_fetches"`
	CleanDirectFetches      int      `json:"clean_direct_fetches"`
	CleanNets24h            int      `json:"clean_nets_24h"`
	CleanASNs24h            int      `json:"clean_asns_24h"`
	CleanNets7d             int      `json:"clean_nets_7d"`
	CleanCrossCountry10m    int      `json:"clean_cross_country_10m"`
	CleanClientFamilies     []string `json:"clean_client_families"`
	CleanResMobNets         int      `json:"clean_res_mob_nets"`
	DomesticProvinces       []string `json:"domestic_provinces"`
	Usage30dGB              float64  `json:"usage_30d_gb"`
	Usage7dGB               float64  `json:"usage_7d_gb"`
	ActiveUsageDays         int      `json:"active_usage_days"`
	DstCheckRatio           float64  `json:"dst_check_ratio"`
	InsiderExactHits        int      `json:"insider_exact_hits"`
	InsiderNetHits          int      `json:"insider_net_hits"`
	BlacklistHits           int      `json:"blacklist_hits"`
	ScriptUAHits            int      `json:"script_ua_hits"`
	CloudClusterPeers       []string `json:"cloud_cluster_peers"`
	ScannerSuppressedShared bool     `json:"scanner_suppressed_shared"`
	RealUsageDamped         bool     `json:"real_usage_damped"`
	Summary                 string   `json:"summary"`
}

// V2Verdict 是 Guard v2 对单账号的输出判定。
type V2Verdict struct {
	AccountID            string          `json:"account_id"`
	IsResellerOwner      bool            `json:"is_reseller_owner"`
	Disposition          string          `json:"disposition"`
	CompatVerdict        string          `json:"compat_verdict"` // "" / watch / would_ban（增量期兼容列）
	PrimaryTrack         string          `json:"primary_track"`
	ManualReviewRequired bool            `json:"manual_review_required"` // 进人工审核清单，人点了才入组/处置
	ArchiveOnlyNote      string          `json:"archive_only_note,omitempty"`
	Scores               V2TrackScores   `json:"scores"`
	MaxScore             int             `json:"max_score"`
	Strong               bool            `json:"strong"`
	Evidence             V2EvidenceChain `json:"evidence"`
	Atoms                []V2Atom        `json:"atoms"`
}
