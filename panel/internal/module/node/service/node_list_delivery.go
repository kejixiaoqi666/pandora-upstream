package service

import (
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// nodeDeliveryFreshWindow 决定用户能不能拿到线路的心跳窗口，刻意比后台 90 秒的 stale 宽。
const nodeDeliveryFreshWindow = 10 * time.Minute

const (
	nodeNoteUnbound         = "未绑定服务器，不下发：先在节点详情「身份与操作」里绑定服务器，再上线"
	nodeNoteNotActive       = "节点不在服务中（草稿、已停用或已退役）"
	nodeNoteNoPool          = "未划入权限组，不服务任何用户"
	nodeNotePoolInactive    = "所在权限组未启用，不下发"
	nodeNotePoolUnbound     = "所在权限组没有绑定任何套餐，不会出现在任何用户的订阅里"
	nodeNoteNeverSeen       = "所在服务器从未上报过心跳，不下发 —— 多半是还没在机器上安装节点端。发出去就是一条必然连不上的线路"
	nodeNoteServerNotReady  = "所属服务器未就绪或已删除，不下发"
	nodeNoteNodeNotReady    = "协议、端口或可连地址不完整，不下发"
	nodeNoteTrafficExceeded = "本周期流量已达上限，已停止下发，节点端也停掉了它的入站；到重置日自动恢复，也可以在节点设置里手动重置或调高上限"
	nodeNoteStale           = "心跳已超时：同套餐还有在线的节点时，订阅里先不给它；同套餐的节点都没心跳时才照发，免得用户的订阅变成空的。先查这台服务器为什么断开"
	nodeNoteDegraded        = "节点报告运行异常（端口被占、入站没起来或配置生效失败），只有当套餐里没有其他可用节点时才会下发它"
)

// nodeDeliveryFacts 是判定「是否下发」时用的输入事实。
type nodeDeliveryFacts struct {
	// Bound：节点绑定了服务器（server_id 非空）
	Bound      bool
	Serving    string
	Pooled     bool
	PoolActive bool
	// PoolBound：所在池被至少一个套餐版本绑定（catalog PoolUsage）
	PoolBound   bool
	EverSeen    bool
	BeatFresh   bool
	Deliverable bool
	ServerReady bool
	Degraded    bool
	// TrafficExceeded：本周期流量已达上限，traffic_exceeded_at 非空
	TrafficExceeded bool
}

// nodeDeliveryVerdict 按顺序判定节点会不会出现在用户订阅里及说明文案。
// 判定顺序：绑定服务器（已退役的除外，删服务器时退役的节点也没有服务器，但已不能再绑） -> 服务状态 -> 划池 -> 池启用 -> 池绑套餐 -> 见过心跳 -> 流量超限 -> 可下发条件 -> 心跳新鲜度 -> 运行降级。
// Deliverable 来自 repo.DeliverableNodeCond（订阅、套餐页、后台三处同一口径）；「池没绑套餐」在池未启用之后判。
func nodeDeliveryVerdict(f nodeDeliveryFacts) (bool, string) {
	if !f.Bound && f.Serving != NodeRetired {
		return false, nodeNoteUnbound
	}
	if f.Serving != "active" {
		return false, nodeNoteNotActive
	}
	if !f.Pooled {
		return false, nodeNoteNoPool
	}
	if !f.PoolActive {
		return false, nodeNotePoolInactive
	}
	if !f.PoolBound {
		return false, nodeNotePoolUnbound
	}
	if !f.EverSeen {
		return false, nodeNoteNeverSeen
	}
	if f.TrafficExceeded {
		return false, nodeNoteTrafficExceeded
	}
	if !f.Deliverable {
		if f.ServerReady {
			return false, nodeNoteNodeNotReady
		}
		return false, nodeNoteServerNotReady
	}
	if !f.BeatFresh {
		return true, nodeNoteStale
	}
	if f.Degraded {
		return true, nodeNoteDegraded
	}
	return true, ""
}

// nodeEffectiveState 从列表行与期望摘要推出配置生效状态。desired 是面板现在为这个节点算出的配置文档 SHA-256
// （ServerConfigs）；节点不在该跑的集合里（草稿、停用、服务器未就绪）时为 nil，只看节点回报的状态。
// 新设计没有代数：有期望摘要时，失败的正是它 → failed，已应用的正是它 → applied，否则 → pending。
func nodeEffectiveState(r repo.NodeListRow, desired *string) (string, *ApplyFailure) {
	var failure *ApplyFailure
	if r.ApplyFailedAt != nil {
		detail := r.ApplyFailedReason
		if r.ApplyFailedDetail != nil && *r.ApplyFailedDetail != "" {
			detail = r.ApplyFailedDetail
		}
		d := ""
		if detail != nil {
			d = *detail
		}
		failure = &ApplyFailure{Phase: "failed", Detail: d, At: *r.ApplyFailedAt}
	}
	if desired != nil {
		switch {
		case r.ApplyFailedSHA256 != nil && *r.ApplyFailedSHA256 == *desired:
			return "failed", failure
		case r.AppliedConfigSHA256 != nil && *r.AppliedConfigSHA256 == *desired:
			return "applied", failure
		default:
			return "pending", failure
		}
	}
	if failure != nil {
		return "failed", failure
	}
	if r.AppliedConfigSHA256 != nil {
		return "applied", nil
	}
	return "", nil
}

// nodeDegraded 表示节点报告运行异常或最近一次配置应用失败。
func nodeDegraded(r repo.NodeListRow) bool {
	if r.ApplyFailedAt != nil {
		return true
	}
	if r.RuntimeStatus == nil {
		return false
	}
	st := *r.RuntimeStatus
	return st == "degraded" || st == "down"
}

// configSkipState 是面板生成配置文档失败、本次下发不含该节点时的生效状态：一律 failed，
// 失败详情写明是面板这边的错（节点端没收到这份配置，会停掉其入站），时间取本次读的时刻。
// 暂缓（Hold，规则集要的数据还没备好）不是失败：节点照旧跑现有配置，数据备好后自动下发，
// 记成 pending、phase=held，后台显示「暂缓下发」并给出卡在哪（含域名表上次下载失败的原因）。
func configSkipState(sk configSkip, now time.Time) (string, *ApplyFailure) {
	if sk.Hold {
		// 后台的标签就是「暂缓下发」，原因里不再重复这几个字
		return "pending", &ApplyFailure{Phase: "held", Detail: strings.TrimPrefix(sk.Reason, errRuleSetPending.Error()+"："), At: now}
	}
	return "failed", &ApplyFailure{Phase: "failed", Detail: "面板生成配置失败：" + sk.Reason, At: now}
}
