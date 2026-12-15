// Package panel 是节点端与面板之间的通道：接入（Enroll）、身份目录、控制会话（Session）。
//
// 只管协议与线格式，不做编排：会话收到的配置、名单、流量回执经 Events 交给 node 包的
// 主循环，主循环要发的心跳、流量、在线、回执经 Send* 交回来。契约见
// docs/architecture.md 第 11 节与 proto/pandora/node/v1/node.proto。
package panel

import (
	"context"
	"errors"
	"net"
	"slices"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// DefaultIdentityDir 是身份目录的缺省位置（与 systemd 单元的 StateDirectory 同在 /var/lib/pandora-native 下）。
const DefaultIdentityDir = "/var/lib/pandora-native/identity"

// DefaultPanelPort 是面板节点通道的缺省端口；--panel 只给主机时补上它。
const DefaultPanelPort = "9443"

// RenewBefore 是证书剩余有效期不到多久时在会话里续期。
const RenewBefore = 10 * 24 * time.Hour

// FeatureUsersDelta 是 Hello 里声明「能收名单增量」的能力名。
const FeatureUsersDelta = "users_delta"

// FeatureUpgrade 是 Hello / Welcome 里「能在线升级」的能力名。
const FeatureUpgrade = "upgrade_v1"

const FeatureUpgradePreflight = "upgrade_preflight_v1"

// FeatureRevert 是 Hello 里「能装回上一版」的能力名（Upgrade.revert）：只和 upgrade_v1 一起声明，
// 指令仍走 upgrade_v1 协商过的那条升级通道。
const FeatureRevert = "revert_v1"

// FeatureDefense 是 Hello / Welcome 里「能收发防御层上报」的能力名（docs/node-defense/DESIGN.md）。
const FeatureDefense = "defense_v1"

// FeatureHy2Hop 是 Hello 里「能监听 Hysteria2 跳跃端口」的能力名。
const FeatureHy2Hop = "hy2_hop"

// FeatureProtoHY3、FeatureProtoFless、FeatureProtoFraw 是 Hello 里「能运行该入站」的能力名，
// 面板要求服务器每个在线实例都报了才投放该协议的节点（docs/protocols/integration.md）。
const (
	FeatureProtoHY3   = "proto_hy3_v1"
	FeatureProtoFless = "proto_fless_v1"
	FeatureProtoFraw  = "proto_fraw_v1"
	// FeatureFrawMedia 表示 fraw 入站能跑 mode=media（docs/protocols/fraw.md 5.2）；面板据此放行媒体模式节点。
	FeatureFrawMedia = "fraw_media_v1"
)

// FeatureSSUoT 是 Hello 里「Shadowsocks（经典与 2022）认 sing UoT 魔术地址」的能力名。
// 面板据此决定订阅里给不给 Shadowsocks 节点写客户端 udp-over-tcp；旧节点端不认，客户端开了 UoT 后 UDP 全断。
const FeatureSSUoT = "ss_uot_v1"

// FeatureRealitySIDMark 是 Hello 里「Reality 入站认专属 short_id（原 short_id 前 4 字节 + 4 字节凭据码）」的能力名。
// 面板据此决定订阅水印开着时给不给这台服务器的 Reality 线路下发专属 short_id；旧节点端不认，握手会被拒。
const FeatureRealitySIDMark = "reality_sid_mark_v1"

// FeatureBandwidthLimit 是 Hello 里「认配置文档顶层 bandwidth_limit_mbps（入站全部上游连接共用的总带宽）」的能力名。
// 旧节点端非严格入站会忽略这个键、照旧不限，fless / fraw 这类严格入站会整份拒收，所以面板在服务器
// 不是每台在线机器都声明了它时，下发前去掉这个键（kernel/node_bandwidth.go）。
const FeatureBandwidthLimit = "bandwidth_limit_v1"

// FeatureConnLimit 是 Hello 里「按名单 User.conn_limit 限制每个用户同时打开的上游连接数」的能力名（kernel/conn_quota.go）。
// 面板只在后台机器详情里说明、不设门：旧节点端忽略这个字段，照旧不限。
const FeatureConnLimit = "conn_limit_v1"

// FeatureAccess 是 Hello / Welcome 里「能收发访问留证上报」的能力名（docs/pdnd-access-log.md）。
const FeatureAccess = "access_v1"

// FeatureOutboundProto 是 Hello 里「出站能拨 vless / vmess / trojan」的能力名
// （outbound 包的客户端出站）。旧节点端不认这几种出站类型，会把整份配置当坏版本，面板据此设门。
const FeatureOutboundProto = "outbound_proto_v1"

// FeatureRuleSets 是 Hello 里「能收分流规则集（RuleSets 消息、配置文档 rule_sets 与 rule_set 匹配器）」的能力名。
const FeatureRuleSets = "rule_sets_v1"

// FeatureOutboundGroup、FeatureSendThrough、FeatureListenIP 是 Hello 里「认出站组 type=group」「出站认 settings.send_through
// （绑源 IP）」「认配置文档顶层 listen_ip（入站只听这个本机 IP）」的能力名。旧节点端不认这几样时要么整份分流拒收、
// 要么静默照旧（从默认 IP 出、听全部地址），面板在服务器不是每台在线机器都声明时不下发用到它们的节点。
const (
	FeatureOutboundGroup = "outbound_group_v1"
	FeatureSendThrough   = "send_through_v1"
	FeatureListenIP      = "listen_ip_v1"
)

// FeatureAudit 是「分流规则审计」的能力名：Hello 里表示节点认配置文档 routes[].audit 并计命中，
// Welcome 里表示面板收 AuditReport（回 AuditAck）。
const FeatureAudit = "audit_v1"

// FeatureSniff 是 Hello 里「能按需嗅探、认 app_protocol 匹配器」的能力名（kernel/sniff_conn.go、sniff_packet.go）。
// 旧节点端见到 app_protocol 会整表拒收分流，所以面板只给服务器全部在线机器都报了它的服务器下发用了这个条件的节点。
const FeatureSniff = "sniff_v1"

// FeatureCertACME 是 Hello 里「能自动申请入站证书（cert_mode=acme）」的能力名，面板可据此分辨节点端支不支持。
const FeatureCertACME = "cert_acme_v1"

// FeatureDNSProviders 是 Hello 里「同一个 features 列表里带着本二进制能用的 DNS-01 托管商清单」的标记；
// 清单是各项 DNSProviderPrefix+正名。没有这个标记的旧版节点端清单未知，面板不得据此判断它不支持某家。
// 带云 SDK 的 Route 53、Azure DNS、Google Cloud DNS、华为云、Linode 已不在清单里（2026-11-03 删）。
const FeatureDNSProviders = "dns_providers_v1"

// FeatureChainExternal 是 Hello 里「出站认 settings.public_only（连上游只连公网，kernel 读走）」的能力名。
// 面板给链式组的外部落地下发 public_only: true；旧节点端不认这个键会静默放行内网目标，所以面板只给服务器全部
// 在线机器都报了它的入口下发外部落地。
const FeatureChainExternal = "chain_external_v1"

// DNSProviderPrefix 是清单里每一项的前缀，例如 "dns:cloudflare"。
const DNSProviderPrefix = "dns:"

// DNSProviderFeatures 把托管商正名清单排成 Hello 的 features 项：标记在前，后面是排序去重后的清单。
func DNSProviderFeatures(names []string) []string {
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	out := make([]string, 0, len(sorted)+1)
	out = append(out, FeatureDNSProviders)
	for _, name := range sorted {
		out = append(out, DNSProviderPrefix+name)
	}
	return out
}

// 身份目录里的文件。
const (
	caFile       = "ca.pem"
	certFile     = "cert.pem"
	keyFile      = "key.pem"
	serverIDFile = "server_id"
	// journalFile 是接入日志：request_id 与私钥在发请求之前落盘，崩溃重跑用同一个 request_id。
	journalFile = "enroll.json"
	// nextDir 是待换上的一套身份文件（接入成功、续期成功时先整套写到这里）。
	nextDir = "next"
	// readyMarker 写在 nextDir 里，表示整套已落盘、可以逐个换上；没有它的 nextDir 是半截，丢弃。
	readyMarker = "ready"
)

// UsersAck 里 ok=false 的原因码。面板对任何 ok=false 都应随后发这个节点的全量名单。
const (
	// UsersReasonVersionMismatch：增量的 from_version 不是本地当前版本，已丢弃。
	UsersReasonVersionMismatch = "version_mismatch"
	// UsersReasonApplyFailed：名单没能装进内核。
	UsersReasonApplyFailed = "apply_failed"
	// UsersReasonResync：内核用户表被清空（入站重建失败、回滚失败等），需要全量重来。
	UsersReasonResync = "resync"
	// UsersReasonIncomplete：全量名单的分块不完整（缺块、乱序、版本中途变了）。
	UsersReasonIncomplete = "incomplete_chunks"
)

// ErrTombstoned 表示面板发来 Tombstone：身份已吊销或服务器已删除，会话不再重连。
var ErrTombstoned = errors.New("面板已吊销本机身份或删除了这台服务器：停止重连、停掉全部代理服务；需要在后台生成新令牌重新接入")

// Dialer 拨号函数（测试注入 bufconn 用），签名与 grpc.WithContextDialer 一致。
type Dialer func(ctx context.Context, addr string) (net.Conn, error)

// EventKind 是会话交给编排层的事件种类。
type EventKind int

const (
	// EventWelcome：流已建立、面板回了 Welcome（每条新流一次）。编排层此时重发未确认的流量、复位回执台账。
	EventWelcome EventKind = iota + 1
	// EventConfig：面板下发这台服务器全部节点的全量配置。
	EventConfig
	// EventUsersFull：某节点的全量名单（各块已收齐）。
	EventUsersFull
	// EventUsersDelta：某节点的名单增量。
	EventUsersDelta
	// EventTrafficAck：面板已落库某份流量上报。
	EventTrafficAck
	// EventDisconnected：当前流断了（之后会按退避重连，除非已 Tombstone）。
	EventDisconnected
	// EventTombstone：面板吊销了身份；会话随后停止重连。
	EventTombstone
	// EventUpgrade：面板下发升级指令；只有 Welcome 协商了 upgrade_v1 的流才该收到，是否执行由编排层判断。
	EventUpgrade
	// EventDefenseSettings：面板下发防御层的开关设置；只有 Welcome 协商了 defense_v1 的流才该收到。
	EventDefenseSettings
	// EventDefenseRules：面板下发防御规则包（L4/L5）；只有 Welcome 协商了 defense_v1 的流才该收到。
	EventDefenseRules
	// EventAccessAck：面板已入库某份访问留证上报（ReportID）；只有 Welcome 协商了 access_v1 的流才该收到。
	EventAccessAck
	// EventRuleSets：面板下发分流规则集内容（RuleSets）；只有 Hello 声明了 rule_sets_v1 的节点才会收到。
	EventRuleSets
	// EventAuditAck：面板已入库某份审计命中上报（ReportID）；只有 Welcome 协商了 audit_v1 的流才该收到。
	EventAuditAck
)

// Event 是会话交给编排层的一条消息，按 Kind 只有对应字段有值。
type Event struct {
	Kind       EventKind
	Welcome    *nodev1.Welcome
	Config     *nodev1.ServerConfig
	UsersFull  *UsersFull
	UsersDelta *nodev1.UsersDelta
	// Upgrade 是 EventUpgrade 的升级指令。
	Upgrade *nodev1.Upgrade
	// DefenseSettings 是 EventDefenseSettings 的开关设置。
	DefenseSettings *nodev1.DefenseSettings
	// RuleSets 是 EventRuleSets 的规则集内容。
	RuleSets *nodev1.RuleSets
	// DefenseRules 是 EventDefenseRules 的规则包。
	DefenseRules *nodev1.DefenseRules
	// HelloUpgrade 是 EventWelcome 时这条流的 Hello 里带的 last_upgrade（没带就是 nil，编排层据此删结果文件）。
	HelloUpgrade *nodev1.UpgradeReport
	// ReportID 是 EventTrafficAck / EventAccessAck / EventAuditAck 确认的 report_id。
	ReportID string
	// Err 是 EventDisconnected 的原因。
	Err error
	// Reason 是 EventTombstone 的原因。
	Reason string
}

// UsersFull 是收齐各块之后的一个节点的全量名单。
type UsersFull struct {
	NodeID  string
	Version string
	Users   []*nodev1.User
}

// AppliedFunc 返回 Hello 里要报的已应用版本（各节点的配置摘要与名单版本）。
// 会话在自己的 goroutine 里调它，实现必须并发安全。
type AppliedFunc func() (configs []*nodev1.AppliedConfig, users []*nodev1.AppliedUsers)
