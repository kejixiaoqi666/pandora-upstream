package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Guard v2 观察组唯一诱饵「坐实与清白自动退出」状态机（纯计算，不依赖库与迁移）。
// 设计要点（解决 watch_groups 群粒度需多轮二分、无法精确归因单号且缺退出机制的问题）：
//   1. 为每个进观察组的账号签发全局唯一的复合诱饵 (BaitIP, BaitPort, BaitHost, BaitSNI)；
//   2. 严格先验校验：用户必须「绑定后实际拉取领走」诱饵（DeliveredPulls >= 1 且时间晚于 FirstDeliveredAt）；
//   3. 严格防栽赃/防客户端自测：用户正常客户端对诱饵做延迟测活或认证请求只计入 SelfCheckHits，不归因敌意触发；
//      仅当唯一 BaitHost/BaitSNI/专有(BaitIP,BaitPort) 遭非自身外部扫描/风险情报/阻塞探针精准命中时才坐实为 confirmed_insider；
//   4. 长期清白自动退组：持续有正常流量消费且达 ClearanceWindow 无敌意触发，自动状态转 cleared；误伤提供一键回滚接口（废弃旧诱饵槽位）。

const (
	CanaryStatusObserving        = "observing"
	CanaryStatusConfirmedInsider = "confirmed_insider"
	CanaryStatusCleared          = "cleared"
	CanaryStatusRolledBack       = "rolled_back"

	CanaryTriggerExternalProbe    = "external_probe"     // 非用户自身已知来源的恶意探测 / 无认证扫描
	CanaryTriggerIntelMatch       = "intel_match"        // 诱饵 Host/SNI/IP:Port 出现在外部风险库或公开抓包样本
	CanaryTriggerFirewallBlocked  = "firewall_blocked"   // 唯一诱饵出口出现高置信阻断且排除普通网络波动
	CanaryTriggerSelfLatencyCheck = "self_latency_check" // 用户自身客户端测活 / 已认证请求（不计敌意）

	canaryDefaultPortMin = 20000
	canaryDefaultPortMax = 59999
)

// CanaryConfig 控制唯一诱饵签发、坐实门槛与清白自动退出参数。
type CanaryConfig struct {
	PortMin                 int
	PortMax                 int
	ClearanceWindow         time.Duration // 领走诱饵后多少天无敌意触发算清白（默认 14 天）
	StaleUnusedExpireWindow time.Duration // 若用户长期根本没拉订阅导致未领走诱饵，超时自动释放槽位（默认 30 天）
	ClearanceMinActiveDays  int           // 清白退组要求期间至少有几天真实节点消费，防完全闲置僵尸号蹭洗白
	ConfirmedCooldown       time.Duration // 清白后同类轻警告防打扰冷却（默认 30 天）
}

// DefaultCanaryConfig 返回诱饵归因默认策略参数。
func DefaultCanaryConfig() CanaryConfig {
	return CanaryConfig{
		PortMin:                 canaryDefaultPortMin,
		PortMax:                 canaryDefaultPortMax,
		ClearanceWindow:         14 * 24 * time.Hour,
		StaleUnusedExpireWindow: 30 * 24 * time.Hour,
		ClearanceMinActiveDays:  5,
		ConfirmedCooldown:       30 * 24 * time.Hour,
	}
}

// CanaryBinding 表示分配给单一观察候选（按账号或订阅+轮次）的唯一诱饵凭证与生命周期。
type CanaryBinding struct {
	BindingID        string     `json:"binding_id"`
	WatchGroupID     int64      `json:"watch_group_id"`
	SubscriptionID   string     `json:"subscription_id"`
	AccountID        string     `json:"account_id"`
	ApprovedBy       string     `json:"approved_by"`
	ApprovedAt       time.Time  `json:"approved_at"`
	Epoch            int        `json:"epoch"`
	BaitIP           string     `json:"bait_ip"`
	BaitPort         int        `json:"bait_port"`
	BaitHost         string     `json:"bait_host"`
	BaitSNI          string     `json:"bait_sni"`
	Status           string     `json:"status"`
	AssignedAt       time.Time  `json:"assigned_at"`
	FirstDeliveredAt *time.Time `json:"first_delivered_at,omitempty"`
	LastDeliveredAt  *time.Time `json:"last_delivered_at,omitempty"`
	DeliveredPulls   int        `json:"delivered_pulls"`
	SelfCheckHits    int        `json:"self_check_hits"`
	HostileHits      int        `json:"hostile_hits"`
	LastHostileAt    *time.Time `json:"last_hostile_at,omitempty"`
	DecidedAt        *time.Time `json:"decided_at,omitempty"`
	DecisionReason   string     `json:"decision_reason,omitempty"`
	Retired          bool       `json:"retired"` // 回滚或失效后置真，禁止历史残留事件再次误归因
}

// CanaryTriggerEvent 描述一条待评估的诱饵命中或探针信号。
type CanaryTriggerEvent struct {
	OccurredAt     time.Time `json:"occurred_at"`
	Kind           string    `json:"kind"`            // external_probe / intel_match / firewall_blocked / self_latency_check
	SourceIP       string    `json:"source_ip"`       // 触发来源 IP（外部扫描源或情报匹配源，空表示探针检测阻断）
	TargetIP       string    `json:"target_ip"`       // 被击中的诱饵 IP
	TargetPort     int       `json:"target_port"`     // 被击中的诱饵端口（0 表示不限端口仅域名/SNI）
	TargetHost     string    `json:"target_host"`     // 被击中或情报泄露的唯一 Host
	TargetSNI      string    `json:"target_sni"`      // TLS ClientHello 中的 SNI
	Authenticated  bool      `json:"authenticated"`   // 通过了代理身份认证
	MatchedBlocked bool      `json:"matched_blocked"` // 仅当 GFW 确认连通性失灵/SNI 阻断时为真
	Note           string    `json:"note"`
}

// CanaryVerdict 描述本次状态推进结果与处置建议。
type CanaryVerdict struct {
	Transitioned bool   `json:"transitioned"`
	NewStatus    string `json:"new_status"`
	Attributed   bool   `json:"attributed"` // true 表示精准坐实到本账号
	Ignored      bool   `json:"ignored"`
	Reason       string `json:"reason"`
}

// CanaryRollbackRecord 是误伤一键回滚的不可变审计摘要。
type CanaryRollbackRecord struct {
	BindingID       string    `json:"binding_id"`
	AccountID       string    `json:"account_id"`
	OperatorID      string    `json:"operator_id"`
	Reason          string    `json:"reason"`
	RolledBackAt    time.Time `json:"rolled_back_at"`
	RetiredBaitHost string    `json:"retired_bait_host"`
	RetiredBaitSNI  string    `json:"retired_bait_sni"`
	RetiredBaitPort int       `json:"retired_bait_port"`
}

// AssignCanary 为人工审核批准入观察组的单一候选订阅确定性签发唯一诱饵（HMAC 派生，未获操作员点击确认不得自动入组）。
func AssignCanary(secret []byte, groupID int64, subID, accountID, approvedBy, hostZone, sniZone string, baitIPs []string, epoch int, now time.Time, cfg CanaryConfig) (CanaryBinding, error) {
	if strings.TrimSpace(approvedBy) == "" {
		return CanaryBinding{}, errors.New("canary: manual operator approval required before watch_group enrollment")
	}
	if len(secret) == 0 || strings.TrimSpace(subID) == "" || strings.TrimSpace(accountID) == "" {
		return CanaryBinding{}, errors.New("canary: missing secret, subscription_id, or account_id")
	}
	if len(baitIPs) == 0 || strings.TrimSpace(hostZone) == "" || strings.TrimSpace(sniZone) == "" {
		return CanaryBinding{}, errors.New("canary: missing bait_ips or bait zones")
	}
	if cfg.PortMin <= 0 || cfg.PortMax <= cfg.PortMin {
		cfg = DefaultCanaryConfig()
	}
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "canary/v1|%d|%s|%s|%d", groupID, strings.TrimSpace(subID), strings.TrimSpace(accountID), epoch)
	sum := mac.Sum(nil)

	ipIdx := int(binary.BigEndian.Uint32(sum[0:4])) % len(baitIPs)
	portSpan := cfg.PortMax - cfg.PortMin + 1
	port := cfg.PortMin + int(binary.BigEndian.Uint32(sum[4:8]))%portSpan
	tokHost := hex.EncodeToString(sum[8:14]) // 12 hex = 48 bit
	tokSNI := hex.EncodeToString(sum[14:20]) // 12 hex = 48 bit

	return CanaryBinding{
		BindingID:      hex.EncodeToString(sum[20:28]),
		WatchGroupID:   groupID,
		SubscriptionID: strings.TrimSpace(subID),
		AccountID:      strings.TrimSpace(accountID),
		ApprovedBy:     strings.TrimSpace(approvedBy),
		ApprovedAt:     now.UTC(),
		Epoch:          epoch,
		BaitIP:         strings.TrimSpace(baitIPs[ipIdx]),
		BaitPort:       port,
		BaitHost:       "b-" + tokHost + "." + strings.TrimPrefix(strings.TrimSpace(hostZone), "."),
		BaitSNI:        "s-" + tokSNI + "." + strings.TrimPrefix(strings.TrimSpace(sniZone), "."),
		Status:         CanaryStatusObserving,
		AssignedAt:     now.UTC(),
	}, nil
}

// RecordCanaryDelivery 记录该账号在订阅拉取时实际领走了这枚唯一诱饵（先验条件）。
func RecordCanaryDelivery(b CanaryBinding, at time.Time) CanaryBinding {
	if b.Retired || b.Status != CanaryStatusObserving {
		return b
	}
	u := at.UTC()
	if b.FirstDeliveredAt == nil {
		b.FirstDeliveredAt = &u
	}
	b.LastDeliveredAt = &u
	b.DeliveredPulls++
	return b
}

// EvaluateCanaryEvent 把诱饵命中或探针信号按「已领走先验 + 唯一匹配 + 非用户自测」规则裁决是否坐实 confirmed_insider。
func EvaluateCanaryEvent(b CanaryBinding, ev CanaryTriggerEvent, userKnownIPs map[string]struct{}, cfg CanaryConfig) (CanaryBinding, CanaryVerdict) {
	if b.Retired || b.Status != CanaryStatusObserving {
		return b, CanaryVerdict{Ignored: true, Reason: "诱饵绑定已终止或非观察状态"}
	}
	if b.DeliveredPulls == 0 || b.FirstDeliveredAt == nil || ev.OccurredAt.Before(*b.FirstDeliveredAt) {
		return b, CanaryVerdict{Ignored: true, Reason: "用户尚未领走该诱饵或事件早于下发时间"}
	}

	// 检查诱饵精确指向匹配：域名、SNI 或 (BaitIP + BaitPort) 至少精准命中其一
	hostHit := ev.TargetHost != "" && strings.EqualFold(strings.TrimSpace(ev.TargetHost), b.BaitHost)
	sniHit := ev.TargetSNI != "" && strings.EqualFold(strings.TrimSpace(ev.TargetSNI), b.BaitSNI)
	portHit := ev.TargetIP != "" && ev.TargetPort > 0 && ev.TargetIP == b.BaitIP && ev.TargetPort == b.BaitPort
	if !hostHit && !sniHit && !portHit {
		return b, CanaryVerdict{Ignored: true, Reason: "未匹配本账号唯一诱饵标识"}
	}

	// 防客户端自检误杀：带真实认证或用户自身已知家宽 IP 发起的非情报/非阻断类测活只作正向使用记录
	if ev.Kind == CanaryTriggerSelfLatencyCheck || ev.Authenticated {
		b.SelfCheckHits++
		return b, CanaryVerdict{Ignored: true, Reason: "已认证或自测延迟访问，属正常客户端行为"}
	}
	if ev.SourceIP != "" && ev.Kind == CanaryTriggerExternalProbe {
		if _, isSelf := userKnownIPs[ev.SourceIP]; isSelf && !sniHit && !hostHit {
			b.SelfCheckHits++
			return b, CanaryVerdict{Ignored: true, Reason: "来自用户自身常用 IP 的端口测活尝试，跳过归因"}
		}
	}

	// 坐实校验：SNI / Host 唯一随机标识命中（情报或扫描）或 确认阻断/第三方外部对独占端口的未认证探测
	confirmed := false
	reason := ""
	switch ev.Kind {
	case CanaryTriggerIntelMatch:
		if hostHit || sniHit || portHit {
			confirmed = true
			reason = "唯一诱饵标识出现在风险情报/泄密样本"
		}
	case CanaryTriggerFirewallBlocked:
		if ev.MatchedBlocked && (hostHit || sniHit || portHit) {
			confirmed = true
			reason = "唯一诱饵节点/SNI 在下发后被确认定向阻断"
		}
	case CanaryTriggerExternalProbe:
		// 未认证第三方对唯一 SNI/Host 发起握手探测，或对仅本账号知道的 (BaitIP, BaitPort) 发起扫描
		if sniHit || hostHit || portHit {
			confirmed = true
			reason = "外部未知来源对唯一诱饵发起非认证扫描/协议探测"
		}
	}
	if !confirmed {
		return b, CanaryVerdict{Ignored: true, Reason: "不满足高排他坐实条件"}
	}

	t := ev.OccurredAt.UTC()
	b.HostileHits++
	b.LastHostileAt = &t
	b.Status = CanaryStatusConfirmedInsider
	b.DecidedAt = &t
	b.DecisionReason = reason
	return b, CanaryVerdict{
		Transitioned: true,
		NewStatus:    CanaryStatusConfirmedInsider,
		Attributed:   true,
		Reason:       reason,
	}
}

// AdvanceCanaryLifecycle 推进长期观察清白退组：下发并有真实消费且满 ClearanceWindow 无敌意触发则自动清白退出。
func AdvanceCanaryLifecycle(b CanaryBinding, activeUsageDays int, now time.Time, cfg CanaryConfig) (CanaryBinding, CanaryVerdict) {
	if cfg.ClearanceWindow <= 0 {
		cfg = DefaultCanaryConfig()
	}
	if b.Retired || b.Status != CanaryStatusObserving {
		return b, CanaryVerdict{Ignored: true, Reason: "非观察状态无需推进"}
	}
	u := now.UTC()
	// 场景 1：根本未曾拉取领走诱饵且长期闲置 → 过期释放槽位，不给伪清白标签
	if b.DeliveredPulls == 0 || b.FirstDeliveredAt == nil {
		if u.Sub(b.AssignedAt) >= cfg.StaleUnusedExpireWindow {
			b.Status = CanaryStatusCleared
			b.Retired = true
			b.DecidedAt = &u
			b.DecisionReason = "长期未拉取未领走诱饵，自动释放诱饵槽位"
			return b, CanaryVerdict{Transitioned: true, NewStatus: CanaryStatusCleared, Reason: b.DecisionReason}
		}
		return b, CanaryVerdict{}
	}
	// 场景 2：已领走、持续有真实使用天数、且经过完整 ClearanceWindow 零敌意触发 → 自动清白退组
	if b.HostileHits == 0 && activeUsageDays >= cfg.ClearanceMinActiveDays && u.Sub(*b.FirstDeliveredAt) >= cfg.ClearanceWindow {
		b.Status = CanaryStatusCleared
		b.Retired = true
		b.DecidedAt = &u
		b.DecisionReason = fmt.Sprintf("领走唯一诱饵后持续活跃 %d 天且满 %d 天无外部探测/封锁触发，自动清白退组", activeUsageDays, int(cfg.ClearanceWindow/(24*time.Hour)))
		return b, CanaryVerdict{Transitioned: true, NewStatus: CanaryStatusCleared, Reason: b.DecisionReason}
	}
	return b, CanaryVerdict{}
}

// RollbackCanary 执行误伤回滚：作废本次诱饵绑定并生成不可变审计回滚单，避免残留历史端口继续误归因。
func RollbackCanary(b CanaryBinding, operatorID, reason string, at time.Time) (CanaryBinding, CanaryRollbackRecord) {
	u := at.UTC()
	rec := CanaryRollbackRecord{
		BindingID:       b.BindingID,
		AccountID:       b.AccountID,
		OperatorID:      strings.TrimSpace(operatorID),
		Reason:          strings.TrimSpace(reason),
		RolledBackAt:    u,
		RetiredBaitHost: b.BaitHost,
		RetiredBaitSNI:  b.BaitSNI,
		RetiredBaitPort: b.BaitPort,
	}
	b.Status = CanaryStatusRolledBack
	b.Retired = true
	b.DecidedAt = &u
	b.DecisionReason = "人工误伤回滚：" + rec.Reason
	return b, rec
}
