// Package core 定义内核抽象。
//
// 节点编排（node/）只认这层抽象，不碰 NativeCore（kernel/）的内部：编排层的
// 「同步用户、上报流量、装入站」与数据面实现解耦，测试里也能换成假内核。
package core

import (
	"context"
	"time"

	"github.com/aegispanel/nodeagent/route"
)

// User 是从面板下发的一个用户。
//
// 字段刻意做成协议无关：UUID 在 VLESS/VMess 里是用户 ID，在 Trojan 里是密码，
// 在 Shadowsocks 里是 PSK 的来源。由各内核实现自行解释，上层只管传递。
type User struct {
	// ID 是面板侧的整数用户号，流量上报时要按它回传
	ID          int64
	UUID        string
	SpeedLimit  int // kbps，0 表示不限
	DeviceLimit int
	// ConnLimit 是同时打开的上游连接数上限（TCP 连接与 UDP 会话合计，同一面板的各入站共用），0 表示不限。
	ConnLimit int
	// ChainCode 非 0 表示这是入口链式成员的别名凭据（UUID 是派生出的成员凭据，ID 仍是本人）；认到它的连接带着这个编号选落地出站。
	ChainCode int
	// ChainGroup 是别名所属的链式组 ID（面板配置文档 chain.group_id），与 ChainCode 一起是成员的稳定身份：
	// 编号只在组内单调、删组重建后会从 1 重来，面板按 (组, 编号) 查成员倍率。普通账号为空
	ChainGroup string
}

// UserTraffic 是一个用户在一个统计周期内的用量。
// 上报后计数器清零，因此这里的值是增量而非累计。
type UserTraffic struct {
	ID int64
	// ChainCode 是走入口链式成员别名凭据的那部分流量的成员编号（User.ChainCode），普通账号为 0。
	// 同一用户按编号分开记、分开报，面板按成员倍率计费
	ChainCode int
	// ChainGroup 是这部分流量的成员所属的链式组（User.ChainGroup），普通账号为空
	ChainGroup string
	Upload     int64
	Download   int64
}

// InboundConfig 描述一个待启动的入站。
//
// Protocol 决定用哪种 inbound；Raw 是面板下发的协议原始配置，
// 各内核实现自己解析 —— 平台不解释协议细节，新增协议不必改这层。
type InboundConfig struct {
	Tag      string
	Protocol string // vless / vmess / trojan / shadowsocks / hysteria2 / tuic / anytls
	Listen   string
	Port     int

	Raw map[string]any
}

// Outbound 是一条出站描述。
//
// Settings 是协议特有参数（server / port / uuid / password / tls …），
// 键名沿用稳定的中立 schema（历史上与 sing-box 命名相近），由
// NativeCore 解析。
type Outbound struct {
	Tag      string
	Type     string
	Settings map[string]any
}

// Route 是一条分流规则。
//
// Matcher 的键同样用 sing-box 的命名：domain / domain_suffix /
// domain_keyword / domain_regex / ip_cidr / rule_set / port / network / protocol。
// 空 Matcher 表示无条件匹配，也就是兜底出口。
type Route struct {
	Matcher     map[string]any
	OutboundTag string
	// Audit 是审计编号（配置文档 routes[].audit），0 表示不审计。
	Audit int64
}

// Routing 是一个节点完整的出站与分流配置。
type Routing struct {
	Outbounds []Outbound
	Routes    []Route
	// Final 是未命中规则时的出站；空表示走内置 direct 出站（面板没给 final 时）。
	Final string
	// RuleSets 是配置文档 rule_sets 里名字到已编译规则集的映射，供 rule_set 匹配器引用；规则集只读、可被多个入站共用。
	RuleSets map[string]*route.RuleSet
}

// Core 是内核必须提供的能力。
//
// 所有方法都要求并发安全：用户同步与流量上报跑在不同的 goroutine 里。
type Core interface {
	// Type 返回内核标识，用于日志
	Type() string

	Start(ctx context.Context) error
	Close() error

	// ApplyInbound 把一个入站和它的出站与分流当一代整体校验并装上，替换同 tag 正在服务的那一代；
	// routing 为 nil 表示该入站直出。失败时若旧一代还在服务，返回 *ConfigApplyError{PreviousPreserved: true}。
	//
	// 按入站而不是按内核设置分流，是因为一个节点端进程会同时服务多个节点，
	// 而每个节点有自己的分流策略 —— 节点 A 要 Netflix 走中转甲、
	// 节点 B 要走中转乙是完全正常的需求。内核内部只有一张路由表，
	// 实现时必须把各节点的规则用「入站限定」隔开，否则会互相污染。
	ApplyInbound(cfg *InboundConfig, routing *Routing) error

	// ApplyInboundWithUsers 同 ApplyInbound，但先把 users 装进新入站、再开始 accept（先有名单、再开 accept）。
	// 入站已装好、名单没装上时返回的错误实现 UsersPreloadFailed() bool 且返回 true（调用方按「入站成功、用户待同步」处理）。
	ApplyInboundWithUsers(cfg *InboundConfig, routing *Routing, users []User) error

	DelInbound(tag string) error

	// AddUsers 增量添加。已存在的 UUID 应当被忽略而不是报错 ——
	// 面板每次下发全量列表，重复是常态而非异常。
	AddUsers(tag string, users []User) error

	// UpsertUsers 按 UUID 新增或覆盖用户属性。用于已授权用户的限速、设备数等
	// 运行时策略变更，不能借用 AddUsers 的重复忽略语义。
	UpsertUsers(tag string, users []User) error

	// DelUsers 按 UUID 移除。不存在的 UUID 同样静默忽略.
	DelUsers(tag string, uuids []string) error

	// GetTraffic 取出并清零该入站上所有用户的流量增量。
	//
	// 取出即清零是刻意的：若分成「读」和「清零」两步，
	// 两步之间产生的流量会被永久丢失，长期运行下累积的误差可观。
	GetTraffic(tag string) ([]UserTraffic, error)

	// OnlineIPs 返回各用户当前的活跃来源 IP，用于设备数限制。
	OnlineIPs(tag string) map[int64][]string

	// SetRouting 只替换这个入站的分流（出站与规则），入站本身、在线连接与用户表都不动；整份校验通过才换，
	// 被拒时旧分流原样保留。调用方只在入站参数没变时用它，否则走 ApplyInbound。
	SetRouting(tag string, cfg *Routing) error

	// InboundReady 只有 tag 是当前发布的那一代、且仍持有运行资源时返回 nil。
	InboundReady(tag string) error

	// SetInboundOwner 登记入站属于哪台服务器（scope 是服务器身份的不透明哈希）的哪个节点；
	// 只影响端口冲突原因里能不能写出占用者节点 id。
	SetInboundOwner(tag, scope, nodeID string)

	// InboundCertNotAfter 返回入站正在用的手填证书（cert_mode=file）的到期时间，心跳报它；内核按间隔热换证书，
	// 这里和握手用的是同一张（到了检查间隔也会先查一次文件）。入站没发布或不用手填证书时返回 false。
	InboundCertNotAfter(tag string) (time.Time, bool)

	// GroupHealth 返回入站当前生效分流里出站组成员的健康，按组、成员在配置里的顺序；心跳报它。
	// 入站没发布、已退场或没用出站组时返回 nil。
	GroupHealth(tag string) []GroupMemberHealth
}

// GroupMemberHealth 是出站组里一个成员现在的健康：Up 为假是连续检查失败、正被跳过（kernel/outbound_group.go）。
type GroupMemberHealth struct {
	Group  string
	Member string
	Up     bool
}

// ConfigApplyError 报告整代更新失败时，上一代入站与分流是否仍可用。
// 运行时用户状态可能已被重建，调用方仍须按自己的权威用户快照补水。
// PreviousPreserved 为 true 时调用方不得再重装入站。
type ConfigApplyError struct {
	Err               error
	PreviousPreserved bool
}

func (e *ConfigApplyError) Error() string { return e.Err.Error() }
func (e *ConfigApplyError) Unwrap() error { return e.Err }
