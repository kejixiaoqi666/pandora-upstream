package core

import "time"

// 防御层向面板上报的数据（docs/node-defense/DESIGN.md I9：只含来源键、场景编号、计数、时间与入站标签）。

// DefenseBucket 是一个时间窗内一个 (来源, 场景, 入站) 的聚合。
type DefenseBucket struct {
	// Source 是来源键：IPv4 地址，或 IPv6 的 /64 前缀地址（与设备键同口径）。
	Source string
	// Scenario 是场景编号，与 nodeapi 的 DefenseScenario 一一对应。
	Scenario uint8
	Count    uint32
	First    time.Time
	Last     time.Time
	// Inbound 是入站标签；经 ScopedCore 取出时已还原成面板自己的节点 id。
	Inbound string
	// Level 是窗口结束时节点对该来源的级别（0..3）。
	Level uint8
	// Authenticated 表示该来源在节点上认证成功过。
	Authenticated bool
	// ObserveOnly 表示来源是 UDP，只观察、不得据此处置。
	ObserveOnly bool
	// PortPairs 是窗口内同一桶里相邻两次连接源端口的比较对数；PortSame 是端口相同的对数；
	// PortSeq 是端口只大了 1～4 的对数。全 0 表示没有采样。
	PortPairs, PortSame, PortSeq uint32
	// Detail 是场景子原因（0 = 没有细分）；目前只有 reality_reject 用，编号见 internal/reality 的 RejectDetail。
	Detail uint8
	// DistinctCredentials 是 auth_fail 桶里窗口内不同失败凭据的个数（上限 32；拿不到凭据的协议为 0）。
	DistinctCredentials uint8
	// Infrastructure 表示来源落在本机配置的基础设施网段里：不计分，按网段折成一桶，Source 是网段的网络地址。
	Infrastructure bool
}

// DefenseStats 是防御层的累计计数（进程启动起单调增）与当前状态。
type DefenseStats struct {
	ThrottledHandshakes uint64
	RefusedFallbacks    uint64
	Tarpitted           uint64
	UDPObserved         uint64
	WouldDegrade        uint64
	WouldTarpit         uint64
	DegradedEvents      uint64
	TrackedSources      uint32
	Mode                string
	Panics              uint64
	Tripped             bool
	// EffectiveLevels 是各级实际生效的状态（本机配置与面板设置取较小者），形如 "L2=enforce,L3=monitor,L4=monitor,L5=monitor"。
	EffectiveLevels string
	// AppliedSettingsRevision 是节点已应用的该面板设置修订号，0 表示还没收到过。
	AppliedSettingsRevision uint64

	// 规则包状态：该面板已应用的最新 seq（0 = 还没有）、本进程所有面板合计的有效规则数、被拒收的包数（含断路器拦下的）、断路器拦下的包数。
	AppliedRulesSeq uint64
	RulesActive     uint32
	RulesRejected   uint64
	BreakerTrips    uint64
	// RuleDrops 是 L4/L5 在 accept 后丢弃的连接数；WouldRuleDrop 是 monitor 状态下「本来会丢」的次数。
	RuleDrops     uint64
	WouldRuleDrop uint64
	// GreyApplied 是灰名单命中后真的抬了来源分数的次数；WouldGrey 是 monitor 下「本来会降级」的次数。
	GreyApplied uint64
	WouldGrey   uint64
	// KernelFW 是内核层状态码（pdnd/kernel 的 FWState*），空串表示没有内核层桥接；KernelFWScanFlags 是端口扫描来源累计标记数。
	KernelFW          string
	KernelFWScanFlags uint64
}

// DefenseWindow 是 DrainDefenseWindow 一次取出的内容。
type DefenseWindow struct {
	Start, End time.Time
	Buckets    []DefenseBucket
	// Dropped 是这个窗口里因桶数到上限而没记下的 (来源, 场景, 入站) 个数。
	Dropped uint64
	Stats   DefenseStats
}

// DefenseReporter 由带防御层的内核实现；node 用类型断言取，没实现就是没有防御层。
type DefenseReporter interface {
	// DrainDefenseWindow 取走 consumer 自上次取以来的窗口并开始下一个。
	// 同一进程里每个面板用自己的 consumer，互不抢数据。第一次调用只登记，窗口从此刻开始。
	DrainDefenseWindow(consumer string, now time.Time) DefenseWindow
}

// PanelDefenseSettings 是面板后台设的防御开关。取值只有 "off"、"monitor"、"enforce"。
type PanelDefenseSettings struct {
	Revision uint64
	Mode     string
	Level2   string
	Level3   string
	Level4   string
	Level5   string
}

// DefenseController 由带防御层的内核实现：把某个面板的开关设置应用到防御层。
// 设置有任何一项不合法就整份拒绝并返回错误，原有设置保持不变。
type DefenseController interface {
	ApplyPanelDefense(consumer string, s PanelDefenseSettings) error
}

// PanelDefenseRules 是面板下发的一份规则包（DefenseRules）：Bundle 与 Signature 见 nodeapi/defrules，PublicKey 在第一次收到时钉住。
type PanelDefenseRules struct {
	Bundle    []byte
	Signature []byte
	KeyID     string
	PublicKey []byte
}

// RulesResult 是一次应用成功的结果。
type RulesResult struct {
	Seq     uint64
	Rules   int
	Added   int
	Removed int
}

// DefenseRuleController 由带防御层的内核实现：把某个面板的规则包验签、过断路器、原子换表。
// 任何一步失败都返回错误并保持旧表不变；seq 不比当前新的重发返回 defrules.ErrStale。
type DefenseRuleController interface {
	ApplyPanelRules(consumer string, r PanelDefenseRules) (RulesResult, error)
}
