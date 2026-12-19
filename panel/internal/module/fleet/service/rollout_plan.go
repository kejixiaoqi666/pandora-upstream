package service

// 节点端收敛（rollout）的判定：给出目标版本后，每一拍按现状算出「这一拍给谁发、谁在等什么、要不要停」。
// 纯函数，不读库、不发任务；事实由 rollout.go 的一拍收集，下发沿用 upgrades.go 的按机器任务。
// 没有「轮次」：每台机器的重试、退避、是否稳定都从它对这个目标的任务记录（server_instance_upgrades）算出来，不另存状态。
// 规格见 .agents/rules/module-fleet.md「收敛」。

import (
	"sort"
	"time"

	"github.com/google/uuid"
)

// 收敛的总开关（fleet_rollout.mode）。
const (
	RolloutOff     = "off"     // 不动
	RolloutObserve = "observe" // 只判定、记下会给谁发，不下发
	RolloutOn      = "on"      // 下发
)

// 一拍的结论（RolloutPlan.State）。
const (
	RolloutIdle    = "idle"    // 关着，或没有目标
	RolloutBlocked = "blocked" // 目标包不可用、旧轮次还在进行等外部原因
	RolloutHalted  = "halted"  // 有证据指向这个版本有问题，停发
	RolloutRolling = "rolling" // 在发，或在等机器就绪
	RolloutSoaking = "soaking" // 有机器能发，但要等已升的机器稳定后才放开下一批
	RolloutDone    = "done"    // 在线的机器都到目标了
)

const (
	// rolloutSoak：升到目标后在线、节点都在跑满这么久才算「稳定」，计入放开下一批的依据
	rolloutSoak = 10 * time.Minute
	// rolloutWatch：升到目标后这么久之内掉线（到现在没回来）或节点起不来，算这个版本的故障证据
	rolloutWatch = 30 * time.Minute
	// rolloutOfflineGrace：掉线超过这么久才算证据（重连抖动不算）
	rolloutOfflineGrace = 2 * time.Minute
	// rolloutOpenMax：同时在途的升级任务上限（12-12 一次发 36 台，面板 6 秒后触内存上限被杀）
	rolloutOpenMax = 8
	// rolloutMinInterval：同一台机器两次升级至少隔这么久
	rolloutMinInterval = 12 * time.Hour
	// rolloutHaltFaulty：累计这么多台有故障证据就停发；还没有一台稳定时（试点阶段）一台就停
	rolloutHaltFaulty = 2
)

// rolloutBackoff 是同一台机器对同一个目标连续失败 n 次（n ≥ 1）后，离最近一次失败至少隔多久再发。
func rolloutBackoff(n int) time.Duration {
	switch {
	case n <= 1:
		return 15 * time.Minute
	case n == 2:
		return time.Hour
	case n == 3:
		return 4 * time.Hour
	default:
		return 12 * time.Hour
	}
}

// rolloutTerminal：这些原因重试也没用，要人上机处理（重跑接入命令），这台对这个目标不再发。
func rolloutTerminal(reason *string) bool {
	if reason == nil {
		return false
	}
	switch *reason {
	case "signature_invalid", UpgradeBlockManifestInvalid, upgradeRollbackFailed:
		return true
	}
	return false
}

// RolloutConfig 是收敛的设置（fleet_rollout 单行与 fleet_rollout_excluded）。
type RolloutConfig struct {
	Mode string
	// Follow：面板带来序号更高的节点包时自动把它定为目标
	Follow bool
	// TargetManifestSHA 是目标包清单的摘要（归档目录名）；空 = 没有目标
	TargetManifestSHA string
	TargetVersion     string
	TargetSerial      uint64
	// TargetSince 是定下这个目标的时刻：只看这之后建的任务。重新指定同一个目标会刷新它，等于把之前的失败与退回记录清零重来
	TargetSince time.Time
	// Pilots 是试点服务器，按顺序优先
	Pilots []uuid.UUID
	// Excluded 是暂不升的服务器与原因
	Excluded  map[uuid.UUID]string
	UpdatedAt time.Time
}

// rolloutJob 是一台机器对当前目标的一次升级任务（kind = upgrade、target_serial = 目标序号、建于 TargetSince 之后）。
type rolloutJob struct {
	Status     string
	ReasonCode *string
	FinishedAt *time.Time
}

// rolloutMachine 是一台机器这一拍的事实。
type rolloutMachine struct {
	ServerID, InstanceID uuid.UUID
	ServerName           string
	// Ready：服务器处于就绪状态
	Ready bool
	// Online：有在途会话（Session 才有值；Session.check 已由 checkedSessions 填好）
	Online  bool
	Session SessionUpgradeInfo
	// LastSeen 是这台机器最近一次心跳
	LastSeen *time.Time
	// FailedNodes 是名下启用的节点里因程序原因没起来的个数（runtime_reason 是 not_started / config_apply_failed）
	FailedNodes int
	// Jobs 是它对当前目标的任务，新的在前
	Jobs []rolloutJob
	// LastUpgradedAt 是它最近一次成功升级（不论目标）的完成时刻
	LastUpgradedAt *time.Time
	// RevertStatus：它对当前目标最新的一条任务是退回（kind = revert、同一个目标序号、建于 TargetSince 之后）时，是那条任务的状态；
	// 没退回过，或退回之后又有升级任务，为空
	RevertStatus string
}

// rolloutInput 是一拍的全部事实。
type rolloutInput struct {
	Now      time.Time
	Config   RolloutConfig
	Target   PdndTarget
	Machines []rolloutMachine
	// MemBusy：面板进程内存用到上限的 60% 以上，这一拍不发
	MemBusy bool
	// BlockedBy 非空时整体不发，内容是原因码（old_round：旧的节点轮次还在进行）
	BlockedBy string
}

// 一台机器这一拍的处置（RolloutMachineView.Decision）。
const (
	RolloutDecisionSend      = "send"      // 这一拍发
	RolloutDecisionOnTarget  = "on_target" // 已在目标
	RolloutDecisionOpen      = "open"      // 任务在途
	RolloutDecisionWait      = "wait"      // 能升，在等（原因见 Reason）
	RolloutDecisionSkip      = "skip"      // 现在不该升（不在线、暂不升、不支持等）
	RolloutDecisionAttention = "attention" // 要人处理
	RolloutDecisionFaulty    = "faulty"    // 有故障证据
)

// RolloutMachineView 是一台机器这一拍的处置与原因（给 pandora fleet rollout 与日志）。
type RolloutMachineView struct {
	ServerID, InstanceID uuid.UUID
	ServerName           string
	Decision             string
	// Reason 是原因码：UpgradeBlock* 之一，或 excluded、deferred、backoff、interval、limit、mem_busy、
	// 任务的原因码（attention）、rolled_back / reverted / offline / nodes_failed（faulty）
	Reason string
	// Until 是 backoff、interval 到点的时刻
	Until *time.Time
	// Revert：停发时要把它经通道退回上一版（在目标上、在线、节点起不来、还没退过）
	Revert bool
}

// RolloutPlan 是一拍的结论。
type RolloutPlan struct {
	State  string
	Reason string
	// Total 是就绪、没排除的机器数；OnTarget 已在目标；Soaked 其中稳定满 rolloutSoak 的；Open 任务在途；Limit 是现在允许暴露在目标上的机器数
	Total, OnTarget, Soaked, Open, Limit int
	Machines                             []RolloutMachineView
}

// Sends 是这一拍要发的机器。
func (p RolloutPlan) Sends() []RolloutMachineView { return p.pick(RolloutDecisionSend) }

// Attention 是要人处理的机器。
func (p RolloutPlan) Attention() []RolloutMachineView { return p.pick(RolloutDecisionAttention) }

// Faulty 是有故障证据的机器。
func (p RolloutPlan) Faulty() []RolloutMachineView { return p.pick(RolloutDecisionFaulty) }

func (p RolloutPlan) pick(decision string) []RolloutMachineView {
	var out []RolloutMachineView
	for _, m := range p.Machines {
		if m.Decision == decision {
			out = append(out, m)
		}
	}
	return out
}

// planRollout 算出这一拍的结论。不改入参。
func planRollout(in rolloutInput) RolloutPlan {
	cfg := in.Config
	switch {
	case cfg.Mode != RolloutObserve && cfg.Mode != RolloutOn:
		return RolloutPlan{State: RolloutIdle, Reason: "off"}
	case cfg.TargetManifestSHA == "":
		return RolloutPlan{State: RolloutIdle, Reason: "no_target"}
	}

	pilotRank := make(map[uuid.UUID]int, len(cfg.Pilots))
	for i, id := range cfg.Pilots {
		if _, dup := pilotRank[id]; !dup {
			pilotRank[id] = i
		}
	}

	plan := RolloutPlan{Machines: make([]RolloutMachineView, 0, len(in.Machines))}
	type candidate struct {
		idx int // plan.Machines 里的位置
	}
	var candidates []candidate
	faulty := 0
	for _, m := range in.Machines {
		v := RolloutMachineView{ServerID: m.ServerID, InstanceID: m.InstanceID, ServerName: m.ServerName}
		_, excluded := cfg.Excluded[m.ServerID]
		counted := m.Ready && !excluded
		if counted {
			plan.Total++
		}

		art, hasArt := in.Target.Artifacts[pdndArchKey(m.Session.Arch)]
		onTargetNow := m.Online && hasArt && m.Session.BinarySHA256 != nil && *m.Session.BinarySHA256 == art.SHA256
		if len(in.Target.Artifacts) == 0 {
			// 目标读不出产物（撤回、归档缺失）时没有摘要可比，按序号认：已在目标上的机器照样计数、照样看故障证据
			onTargetNow = m.Online && m.Session.BuildSerial == cfg.TargetSerial
		}
		latest, reached := rolloutJob{}, (*time.Time)(nil)
		if len(m.Jobs) > 0 {
			latest = m.Jobs[0]
			if latest.Status == UpgradeSucceeded {
				reached = latest.FinishedAt
			}
		}
		open := upgradeOpen(latest.Status)
		// 刚升到目标、还在观察期内才起不来的节点算到这个版本头上（之后才坏的多半是后来改的配置）
		watching := reached != nil && in.Now.Sub(*reached) < rolloutWatch
		// 升到目标后观察期内掉线、到现在没回来：最后一次心跳在观察期结束之前。不随观察期过去而作废，
		// 否则试点升完就失联的话，每过一个观察期会再送一台；它回来（或被排除）才不算
		lost := reached != nil && !m.Online &&
			(m.LastSeen == nil || (m.LastSeen.Before(reached.Add(rolloutWatch)) && in.Now.Sub(*m.LastSeen) > rolloutOfflineGrace))
		// 暂不升的服务器不算证据：人查明是那台机器自己的事，排除它就能接着发
		evidence := !excluded

		switch {
		case evidence && hasRolledBack(m.Jobs):
			v.Decision, v.Reason = RolloutDecisionFaulty, UpgradeRolledBack
		case evidence && (upgradeOpen(m.RevertStatus) || m.RevertStatus == UpgradeSucceeded):
			// 经通道退回过这个目标（在途的也算：已经有人或上一拍判它要退）
			v.Decision, v.Reason = RolloutDecisionFaulty, "reverted"
		case evidence && lost:
			v.Decision, v.Reason = RolloutDecisionFaulty, "offline"
		case evidence && watching && onTargetNow && m.FailedNodes > 0:
			// 只自动退一次：退回任务没成的交人处理，不每拍重发
			v.Decision, v.Reason, v.Revert = RolloutDecisionFaulty, "nodes_failed", m.Session.RevertV1 && m.RevertStatus == ""
		case open:
			v.Decision = RolloutDecisionOpen
		case onTargetNow:
			v.Decision = RolloutDecisionOnTarget
		case !counted:
			v.Decision, v.Reason = RolloutDecisionSkip, UpgradeBlockNotReady
			if excluded {
				v.Reason = "excluded"
			}
		case !m.Online:
			v.Decision, v.Reason = RolloutDecisionSkip, UpgradeBlockNotConnected
		default:
			v = rolloutEligibility(in, m, v)
		}

		// 暴露在目标上的机器：已在目标（含观察期内掉线的）与任务在途的
		switch v.Decision {
		case RolloutDecisionFaulty:
			faulty++
			if v.Reason != UpgradeRolledBack && v.Reason != "reverted" {
				plan.OnTarget++
			}
		case RolloutDecisionOpen:
			plan.Open++
		case RolloutDecisionOnTarget:
			plan.OnTarget++
			// 不是经在线升级到的（首装、重装）没有任务记录，按稳定算
			if m.FailedNodes == 0 && (reached == nil || in.Now.Sub(*reached) >= rolloutSoak) {
				plan.Soaked++
			}
		}
		plan.Machines = append(plan.Machines, v)
		if v.Decision == RolloutDecisionSend {
			candidates = append(candidates, candidate{idx: len(plan.Machines) - 1})
		}
	}
	plan.Limit = 1 + 4*plan.Soaked

	// 试点在前，其余按服务器 id、机器 id，每一拍顺序固定
	sort.SliceStable(candidates, func(a, b int) bool {
		ma, mb := plan.Machines[candidates[a].idx], plan.Machines[candidates[b].idx]
		ra, pa := pilotRank[ma.ServerID]
		rb, pb := pilotRank[mb.ServerID]
		if pa != pb {
			return pa
		}
		if pa && ra != rb {
			return ra < rb
		}
		if ma.ServerID != mb.ServerID {
			return ma.ServerID.String() < mb.ServerID.String()
		}
		return ma.InstanceID.String() < mb.InstanceID.String()
	})

	hold := func(reason string) {
		for _, c := range candidates {
			plan.Machines[c.idx].Decision, plan.Machines[c.idx].Reason = RolloutDecisionWait, reason
		}
	}
	if in.BlockedBy == "" && in.Target.Available && (faulty >= rolloutHaltFaulty || (faulty > 0 && plan.Soaked == 0)) {
		hold("halted")
		plan.State, plan.Reason = RolloutHalted, "faulty"
		return plan
	}
	// 只有停发时才退回：没停发说明只有一台、别的都稳定，多半是那台机器自己的事；整体不发（旧轮次、目标不可用）时也不动机器
	for i := range plan.Machines {
		plan.Machines[i].Revert = false
	}
	switch {
	case in.BlockedBy != "":
		hold("blocked")
		plan.State, plan.Reason = RolloutBlocked, in.BlockedBy
		return plan
	case !in.Target.Available:
		hold(in.Target.Reason)
		plan.State, plan.Reason = RolloutBlocked, in.Target.Reason
		return plan
	}

	budget := plan.Limit - plan.OnTarget - plan.Open
	if room := rolloutOpenMax - plan.Open; room < budget {
		budget = room
	}
	// 没有时间窗口：什么钟点都发（xiaobai 12-19 定去掉夜间不发）；能不能切由节点自己看连接排空没有
	pause := ""
	if in.MemBusy {
		pause = "mem_busy"
	}
	sent, limited := 0, 0
	for _, c := range candidates {
		switch {
		case pause != "":
			plan.Machines[c.idx].Decision, plan.Machines[c.idx].Reason = RolloutDecisionWait, pause
		case sent < budget:
			sent++
		default:
			limited++
			plan.Machines[c.idx].Decision, plan.Machines[c.idx].Reason = RolloutDecisionWait, "limit"
		}
	}

	waiting := 0
	for _, v := range plan.Machines {
		if v.Decision == RolloutDecisionWait {
			waiting++
		}
	}
	switch {
	case sent > 0 || plan.Open > 0:
		plan.State = RolloutRolling
	case pause != "" && len(candidates) > 0:
		plan.State, plan.Reason = RolloutRolling, pause
	case limited > 0:
		plan.State, plan.Reason = RolloutSoaking, "limit"
	case waiting > 0:
		plan.State, plan.Reason = RolloutRolling, "waiting"
	default:
		plan.State = RolloutDone
	}
	return plan
}

// rolloutEligibility 判一台在线、就绪、没排除、不在目标上的机器这一拍能不能发：能发记 send（是否真发还要过放量上限）。
func rolloutEligibility(in rolloutInput, m rolloutMachine, v RolloutMachineView) RolloutMachineView {
	// 对这个目标连续失败的次数与最近一次失败
	fails := 0
	for _, j := range m.Jobs {
		if j.Status != UpgradeFailed && j.Status != UpgradeTimedOut {
			break
		}
		fails++
	}
	if fails > 0 {
		last := m.Jobs[0]
		if rolloutTerminal(last.ReasonCode) {
			v.Decision, v.Reason = RolloutDecisionAttention, *last.ReasonCode
			return v
		}
	}
	if _, reason := upgradeBlock(in.Target, upgradeFacts{Ready: true, Online: true, Session: m.Session}); reason != "" {
		v.Decision, v.Reason = RolloutDecisionSkip, reason
		switch reason {
		case "draining", "preflight_unknown":
			// 节点自己说现在不能切（上一代没排空、自检还没到）：等它
			v.Decision = RolloutDecisionWait
		case UpgradeBlockNoSupport, UpgradeBlockArchUnsupported:
			v.Decision = RolloutDecisionAttention
		}
		return v
	}
	if m.Session.Report.AutoDeferred {
		v.Decision, v.Reason = RolloutDecisionWait, "deferred"
		return v
	}
	if fails > 0 && m.Jobs[0].FinishedAt != nil {
		if until := m.Jobs[0].FinishedAt.Add(rolloutBackoff(fails)); in.Now.Before(until) {
			v.Decision, v.Reason, v.Until = RolloutDecisionWait, "backoff", &until
			return v
		}
	}
	if m.LastUpgradedAt != nil {
		if until := m.LastUpgradedAt.Add(rolloutMinInterval); in.Now.Before(until) {
			v.Decision, v.Reason, v.Until = RolloutDecisionWait, "interval", &until
			return v
		}
	}
	v.Decision = RolloutDecisionSend
	return v
}

func hasRolledBack(jobs []rolloutJob) bool {
	for _, j := range jobs {
		if j.Status == UpgradeRolledBack {
			return true
		}
	}
	return false
}
