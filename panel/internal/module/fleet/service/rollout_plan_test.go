package service

// 收敛判定（planRollout）的单测：不连库。每条用例对着一种容易写错的地方：放量上限、退避、故障证据与停发、各种「等」的原因。

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 北京时间 12:00
var rolloutNoon = time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)

func rolloutID(i int) uuid.UUID {
	return uuid.MustParse(fmt.Sprintf("00000000-0000-7000-8000-%012d", i))
}

type machineOpt func(*rolloutMachine)

// oldMachine 是一台在线、就绪、跑着旧版、能升的机器。
func oldMachine(i int, opts ...machineOpt) rolloutMachine {
	old := strings.Repeat("b", 64)
	seen := rolloutNoon
	m := rolloutMachine{
		ServerID: rolloutID(i), InstanceID: rolloutID(i), ServerName: fmt.Sprintf("s%d", i),
		Ready: true, Online: true, LastSeen: &seen,
		Session: SessionUpgradeInfo{UpgradeV1: true, RevertV1: true, BuildSerial: 1, Arch: "amd64", BinarySHA256: &old},
	}
	for _, o := range opts {
		o(&m)
	}
	return m
}

// onTarget 让机器跑着目标版本；ago 非零表示它是 ago 之前经在线升级到的。
func onTarget(ago time.Duration) machineOpt {
	return func(m *rolloutMachine) {
		sha := upgradeTestTarget().Artifacts["linux-amd64"].SHA256
		m.Session.BinarySHA256 = &sha
		m.Session.BuildSerial = upgradeTestTarget().Serial
		if ago > 0 {
			at := rolloutNoon.Add(-ago)
			m.Jobs = []rolloutJob{{Status: UpgradeSucceeded, FinishedAt: &at}}
		}
	}
}

func withJobs(jobs ...rolloutJob) machineOpt {
	return func(m *rolloutMachine) { m.Jobs = jobs }
}

func job(status, reason string, ago time.Duration) rolloutJob {
	j := rolloutJob{Status: status}
	if reason != "" {
		j.ReasonCode = &reason
	}
	if !upgradeOpen(status) {
		at := rolloutNoon.Add(-ago)
		j.FinishedAt = &at
	}
	return j
}

func offline(lastSeenAgo time.Duration) machineOpt {
	return func(m *rolloutMachine) {
		at := rolloutNoon.Add(-lastSeenAgo)
		m.Online, m.Session, m.LastSeen = false, SessionUpgradeInfo{}, &at
	}
}

func rolloutIn(machines ...rolloutMachine) rolloutInput {
	return rolloutInput{
		Now:      rolloutNoon,
		Config:   RolloutConfig{Mode: RolloutObserve, TargetManifestSHA: strings.Repeat("c", 64), TargetVersion: "v2026.10.21", TargetSerial: 100},
		Target:   upgradeTestTarget(),
		Machines: machines,
	}
}

func olds(from, n int) []rolloutMachine {
	out := make([]rolloutMachine, n)
	for i := range out {
		out[i] = oldMachine(from + i)
	}
	return out
}

// decisionOf 返回第 i 号机器的处置与原因。
func decisionOf(t *testing.T, p RolloutPlan, i int) (string, string) {
	t.Helper()
	for _, m := range p.Machines {
		if m.InstanceID == rolloutID(i) {
			return m.Decision, m.Reason
		}
	}
	t.Fatalf("结论里没有 %d 号机器", i)
	return "", ""
}

func wantDecision(t *testing.T, p RolloutPlan, i int, decision, reason string) {
	t.Helper()
	if d, r := decisionOf(t, p, i); d != decision || r != reason {
		t.Fatalf("%d 号机器 = %s/%s，要 %s/%s", i, d, r, decision, reason)
	}
}

func TestRolloutIdleWithoutModeOrTarget(t *testing.T) {
	in := rolloutIn(olds(1, 3)...)
	in.Config.Mode = RolloutOff
	if p := planRollout(in); p.State != RolloutIdle || len(p.Sends()) != 0 {
		t.Fatalf("关着：%+v", p)
	}
	in = rolloutIn(olds(1, 3)...)
	in.Config.TargetManifestSHA = ""
	if p := planRollout(in); p.State != RolloutIdle || p.Reason != "no_target" || len(p.Sends()) != 0 {
		t.Fatalf("没有目标：%+v", p)
	}
}

func TestRolloutPilotFirst(t *testing.T) {
	// 试点是 id 最大的那台：按 id 排会选 1 号
	in := rolloutIn(olds(1, 5)...)
	in.Config.Pilots = []uuid.UUID{rolloutID(5)}
	p := planRollout(in)
	if s := p.Sends(); len(s) != 1 || s[0].InstanceID != rolloutID(5) {
		t.Fatalf("没有机器在目标上时只发试点一台：%+v", s)
	}
	if p.State != RolloutRolling || p.Limit != 1 {
		t.Fatalf("state=%s limit=%d", p.State, p.Limit)
	}
	wantDecision(t, p, 1, RolloutDecisionWait, "limit")

	// 试点不在线：换一台顶上，不卡住
	in.Machines[4] = oldMachine(5, offline(time.Hour))
	if s := planRollout(in).Sends(); len(s) != 1 || s[0].InstanceID != rolloutID(1) {
		t.Fatalf("试点不可用时按 id 顺序挑一台：%+v", s)
	}
}

func TestRolloutRampFollowsSoakedMachines(t *testing.T) {
	// 1 台稳定满 10 分钟：上限 5，已占 1，再发 4
	in := rolloutIn(append([]rolloutMachine{oldMachine(1, onTarget(11*time.Minute))}, olds(2, 10)...)...)
	p := planRollout(in)
	if p.Soaked != 1 || p.Limit != 5 || len(p.Sends()) != 4 {
		t.Fatalf("soaked=%d limit=%d sends=%d", p.Soaked, p.Limit, len(p.Sends()))
	}
	// 才 9 分钟：还不算稳定，上限 1 已被它占着，一台不发，等它
	in.Machines[0] = oldMachine(1, onTarget(9*time.Minute))
	p = planRollout(in)
	if p.Soaked != 0 || len(p.Sends()) != 0 || p.State != RolloutSoaking {
		t.Fatalf("soaked=%d sends=%d state=%s", p.Soaked, len(p.Sends()), p.State)
	}
	// 不是经在线升级到目标的（首装、重装）没有任务记录，按稳定算
	in.Machines[0] = oldMachine(1, onTarget(0))
	if p = planRollout(in); p.Soaked != 1 || len(p.Sends()) != 4 {
		t.Fatalf("没有任务记录的在目标机器：soaked=%d sends=%d", p.Soaked, len(p.Sends()))
	}
}

func TestRolloutOpenJobsCapConcurrency(t *testing.T) {
	var ms []rolloutMachine
	for i := 1; i <= 5; i++ {
		ms = append(ms, oldMachine(i, onTarget(time.Hour)))
	}
	for i := 6; i <= 11; i++ {
		ms = append(ms, oldMachine(i, withJobs(job(UpgradeSent, "", 0))))
	}
	ms = append(ms, olds(12, 20)...)
	// 上限 21，已占 5 + 在途 6，还能放 10；但同时在途至多 8，只剩 2
	p := planRollout(rolloutIn(ms...))
	if p.Limit != 21 || p.Open != 6 || len(p.Sends()) != 2 {
		t.Fatalf("limit=%d open=%d sends=%d", p.Limit, p.Open, len(p.Sends()))
	}
}

func TestRolloutBackoffPerMachine(t *testing.T) {
	soaked := oldMachine(1, onTarget(time.Hour))
	cases := []struct {
		name string
		jobs []rolloutJob
		send bool
	}{
		{"失败 1 次 14 分钟前", []rolloutJob{job(UpgradeFailed, "apply_failed", 14*time.Minute)}, false},
		{"失败 1 次 16 分钟前", []rolloutJob{job(UpgradeFailed, "apply_failed", 16*time.Minute)}, true},
		{"连着 2 次，最近 59 分钟前", []rolloutJob{job(UpgradeTimedOut, "", 59*time.Minute), job(UpgradeFailed, "download_failed", 3*time.Hour)}, false},
		{"连着 2 次，最近 61 分钟前", []rolloutJob{job(UpgradeTimedOut, "", 61*time.Minute), job(UpgradeFailed, "download_failed", 3*time.Hour)}, true},
		{"连着 3 次，最近 3 小时 59 分前", []rolloutJob{
			job(UpgradeFailed, "apply_failed", 239*time.Minute), job(UpgradeFailed, "apply_failed", 6*time.Hour),
			job(UpgradeFailed, "apply_failed", 8*time.Hour),
		}, false},
		{"连着 3 次，最近 4 小时 1 分前", []rolloutJob{
			job(UpgradeFailed, "apply_failed", 241*time.Minute), job(UpgradeFailed, "apply_failed", 6*time.Hour),
			job(UpgradeFailed, "apply_failed", 8*time.Hour),
		}, true},
		{"连着 4 次，最近 11 小时前", []rolloutJob{
			job(UpgradeFailed, "apply_failed", 11*time.Hour), job(UpgradeFailed, "apply_failed", 20*time.Hour),
			job(UpgradeFailed, "apply_failed", 30*time.Hour), job(UpgradeFailed, "apply_failed", 40*time.Hour),
		}, false},
		{"连着 4 次，最近 13 小时前", []rolloutJob{
			job(UpgradeFailed, "apply_failed", 13*time.Hour), job(UpgradeFailed, "apply_failed", 20*time.Hour),
			job(UpgradeFailed, "apply_failed", 30*time.Hour), job(UpgradeFailed, "apply_failed", 40*time.Hour),
		}, true},
	}
	for _, c := range cases {
		p := planRollout(rolloutIn(soaked, oldMachine(2, withJobs(c.jobs...))))
		d, r := decisionOf(t, p, 2)
		if c.send && d != RolloutDecisionSend {
			t.Fatalf("%s：该发，得到 %s/%s", c.name, d, r)
		}
		if !c.send && (d != RolloutDecisionWait || r != "backoff") {
			t.Fatalf("%s：该等退避，得到 %s/%s", c.name, d, r)
		}
	}
}

func TestRolloutTerminalReasonNeedsAttention(t *testing.T) {
	p := planRollout(rolloutIn(oldMachine(1, onTarget(time.Hour)),
		oldMachine(2, withJobs(job(UpgradeFailed, "signature_invalid", 72*time.Hour)))))
	wantDecision(t, p, 2, RolloutDecisionAttention, "signature_invalid")
	if len(p.Sends()) != 0 || p.State != RolloutDone {
		t.Fatalf("要人处理的不再发，也不算没升完：sends=%d state=%s", len(p.Sends()), p.State)
	}
}

// 12-16 的情形：一台没升成（旧版照常服务），别的机器照常升。
func TestRolloutOneFailedMachineDoesNotBlockOthers(t *testing.T) {
	p := planRollout(rolloutIn(
		oldMachine(1, onTarget(time.Hour)),
		oldMachine(2, withJobs(job(UpgradeFailed, "apply_failed", time.Minute))),
		oldMachine(3),
	))
	wantDecision(t, p, 2, RolloutDecisionWait, "backoff")
	wantDecision(t, p, 3, RolloutDecisionSend, "")
	if p.State != RolloutRolling {
		t.Fatalf("state=%s", p.State)
	}
}

func TestRolloutHaltsOnVersionEvidence(t *testing.T) {
	rolledBack := func(i int) rolloutMachine {
		return oldMachine(i, withJobs(job(UpgradeRolledBack, "confirm_timeout", 5*time.Minute)))
	}
	// 试点阶段（还没有一台稳定）：一台装回旧版就停
	p := planRollout(rolloutIn(rolledBack(1), oldMachine(2)))
	if p.State != RolloutHalted || len(p.Sends()) != 0 {
		t.Fatalf("试点装回旧版应停发：%+v", p)
	}
	wantDecision(t, p, 2, RolloutDecisionWait, "halted")
	// 已有稳定的机器：一台装回旧版多半是它自己的事，别的照发，它自己不再发
	p = planRollout(rolloutIn(oldMachine(9, onTarget(time.Hour)), rolledBack(1), oldMachine(2)))
	if p.State != RolloutRolling {
		t.Fatalf("一台有证据不该停：state=%s", p.State)
	}
	wantDecision(t, p, 1, RolloutDecisionFaulty, UpgradeRolledBack)
	wantDecision(t, p, 2, RolloutDecisionSend, "")
	// 两台：停
	p = planRollout(rolloutIn(oldMachine(9, onTarget(time.Hour)), rolledBack(1), rolledBack(3), oldMachine(2)))
	if p.State != RolloutHalted || len(p.Sends()) != 0 {
		t.Fatalf("两台有证据应停发：state=%s sends=%d", p.State, len(p.Sends()))
	}
}

// 升完观察期内掉线、到现在没回来的机器一直是证据：不随观察期过去而作废，否则试点阶段每半小时会再送一台。
func TestRolloutOfflineAfterUpgradeIsEvidenceUntilBack(t *testing.T) {
	reached := func(ago, lastSeenAgo time.Duration) rolloutMachine {
		return oldMachine(1, onTarget(ago), offline(lastSeenAgo))
	}
	cases := []struct {
		name          string
		m             rolloutMachine
		decision, why string
	}{
		{"升完 5 分钟、掉线 3 分钟", reached(5*time.Minute, 3*time.Minute), RolloutDecisionFaulty, "offline"},
		{"升完 5 分钟、掉线 1 分钟（重连抖动）", reached(5*time.Minute, time.Minute), RolloutDecisionSkip, UpgradeBlockNotConnected},
		{"升完 3 小时、升完 5 分钟就掉线再没回来", reached(3*time.Hour, 175*time.Minute), RolloutDecisionFaulty, "offline"},
		{"升完 3 小时、观察期最后一刻掉线再没回来", reached(3*time.Hour, 151*time.Minute), RolloutDecisionFaulty, "offline"},
		{"升完 3 小时、过了观察期才掉线（机器自己的事）", reached(3*time.Hour, 149*time.Minute), RolloutDecisionSkip, UpgradeBlockNotConnected},
	}
	for _, c := range cases {
		p := planRollout(rolloutIn(c.m, oldMachine(2)))
		if d, r := decisionOf(t, p, 1); d != c.decision || r != c.why {
			t.Fatalf("%s：得到 %s/%s，要 %s/%s", c.name, d, r, c.decision, c.why)
		}
	}
	// 试点升完就掉线、40 分钟了还没回来：一直停着，不给下一台发
	p := planRollout(rolloutIn(reached(40*time.Minute, 35*time.Minute), oldMachine(2)))
	if p.State != RolloutHalted || len(p.Sends()) != 0 {
		t.Fatalf("试点掉线没回来应一直停发：state=%s sends=%d", p.State, len(p.Sends()))
	}
	// 它回来了（在目标上、在线）：不再是证据
	p = planRollout(rolloutIn(oldMachine(1, onTarget(40*time.Minute)), oldMachine(2)))
	wantDecision(t, p, 1, RolloutDecisionOnTarget, "")
	if len(p.Sends()) != 1 {
		t.Fatalf("试点回来并稳定后接着发：%+v", p.Sends())
	}
}

// 经通道退回过这个目标（任务在途或成功）是证据，而且不再给它发；退回没成的不算。
func TestRolloutRevertedIsEvidence(t *testing.T) {
	reverted := func(status string) rolloutMachine {
		return oldMachine(1, withJobs(job(UpgradeSucceeded, "", 3*time.Hour)), func(m *rolloutMachine) { m.RevertStatus = status })
	}
	for _, status := range []string{UpgradeSucceeded, UpgradeSent} {
		p := planRollout(rolloutIn(reverted(status), oldMachine(2)))
		wantDecision(t, p, 1, RolloutDecisionFaulty, "reverted")
		if p.State != RolloutHalted || len(p.Sends()) != 0 || p.OnTarget != 0 {
			t.Fatalf("退回 %s：试点退回过应停发、不算在目标上：state=%s sends=%d on_target=%d", status, p.State, len(p.Sends()), p.OnTarget)
		}
	}
	// 退回没成（节点拒绝）：机器还在原样，不凭这条任务当证据
	p := planRollout(rolloutIn(reverted(UpgradeFailed), oldMachine(2)))
	if d, _ := decisionOf(t, p, 1); d == RolloutDecisionFaulty {
		t.Fatalf("退回没成不该算证据：%+v", p.Machines)
	}
	// 节点起不来的机器只自动退一次：退过（不论成没成）就不再标退回
	broken := oldMachine(1, onTarget(5*time.Minute), func(m *rolloutMachine) { m.FailedNodes, m.RevertStatus = 1, UpgradeFailed })
	p = planRollout(rolloutIn(broken, oldMachine(2)))
	if f := p.Faulty(); p.State != RolloutHalted || len(f) != 1 || f[0].Reason != "nodes_failed" || f[0].Revert {
		t.Fatalf("退回失败过的不再自动退：state=%s faulty=%+v", p.State, f)
	}
}

// 暂不升的服务器不算证据：人查明是那台机器自己的事，把它排除就能接着发。
func TestRolloutExcludedMachineIsNotEvidence(t *testing.T) {
	in := rolloutIn(oldMachine(1, withJobs(job(UpgradeRolledBack, "confirm_timeout", 5*time.Minute))),
		oldMachine(3, onTarget(3*time.Hour), offline(175*time.Minute)), oldMachine(2))
	if p := planRollout(in); p.State != RolloutHalted {
		t.Fatalf("两台有证据应停发：state=%s", p.State)
	}
	in.Config.Excluded = map[uuid.UUID]string{rolloutID(1): "机器自己的事", rolloutID(3): "机房断网"}
	p := planRollout(in)
	wantDecision(t, p, 1, RolloutDecisionSkip, "excluded")
	wantDecision(t, p, 3, RolloutDecisionSkip, "excluded")
	if s := p.Sends(); p.State != RolloutRolling || len(s) != 1 || s[0].InstanceID != rolloutID(2) {
		t.Fatalf("排除后接着发：state=%s sends=%+v", p.State, s)
	}
}

func TestRolloutNodesFailedRevertsOnlyWhenHalted(t *testing.T) {
	broken := oldMachine(1, onTarget(5*time.Minute), func(m *rolloutMachine) { m.FailedNodes = 1 })
	// 试点升完节点起不来：停发，并把它退回
	p := planRollout(rolloutIn(broken, oldMachine(2)))
	if p.State != RolloutHalted {
		t.Fatalf("state=%s", p.State)
	}
	if f := p.Faulty(); len(f) != 1 || f[0].Reason != "nodes_failed" || !f[0].Revert {
		t.Fatalf("停发时节点起不来的那台要退回：%+v", f)
	}
	// 别的机器都稳定、只有它：不停发，也不自动退回
	p = planRollout(rolloutIn(oldMachine(9, onTarget(time.Hour)), broken, oldMachine(2)))
	if f := p.Faulty(); p.State == RolloutHalted || len(f) != 1 || f[0].Revert {
		t.Fatalf("没停发时不退回：state=%s faulty=%+v", p.State, f)
	}
	// 过了观察期才起不来的节点（多半是后来改的配置）不算这个版本的证据
	late := oldMachine(1, onTarget(31*time.Minute), func(m *rolloutMachine) { m.FailedNodes = 1 })
	p = planRollout(rolloutIn(late, oldMachine(2)))
	wantDecision(t, p, 1, RolloutDecisionOnTarget, "")
	if p.Soaked != 0 {
		t.Fatalf("节点没起来的不算稳定：soaked=%d", p.Soaked)
	}
}

// 没有时间窗口：北京时间半夜和白天一样发（旧脚本 22:40 到 08:00 不发，12-19 去掉）。
func TestRolloutSendsAtAnyHour(t *testing.T) {
	for _, hour := range []int{3, 8, 12, 23} {
		in := rolloutIn(oldMachine(1, onTarget(0)), oldMachine(2))
		in.Now = time.Date(2026, 12, 19, hour, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
		if d, r := decisionOf(t, planRollout(in), 2); d != RolloutDecisionSend {
			t.Fatalf("北京时间 %d 点该发：%s/%s", hour, d, r)
		}
	}
}

func TestRolloutWaitReasons(t *testing.T) {
	soaked := oldMachine(1, onTarget(time.Hour))
	recent := rolloutNoon.Add(-11 * time.Hour)
	longAgo := rolloutNoon.Add(-13 * time.Hour)
	cases := []struct {
		name          string
		m             rolloutMachine
		decision, why string
	}{
		{"节点要求暂缓", oldMachine(2, func(m *rolloutMachine) { m.Session.Report.AutoDeferred = true }), RolloutDecisionWait, "deferred"},
		{"上一代没排空", oldMachine(2, func(m *rolloutMachine) {
			m.Session.PreflightV1, m.Session.check = true, &PreflightView{block: "draining"}
		}), RolloutDecisionWait, "draining"},
		{"11 小时前刚升过", oldMachine(2, func(m *rolloutMachine) { m.LastUpgradedAt = &recent }), RolloutDecisionWait, "interval"},
		{"13 小时前升过", oldMachine(2, func(m *rolloutMachine) { m.LastUpgradedAt = &longAgo }), RolloutDecisionSend, ""},
		{"服务器没就绪", oldMachine(2, func(m *rolloutMachine) { m.Ready = false }), RolloutDecisionSkip, UpgradeBlockNotReady},
		{"不支持在线升级", oldMachine(2, func(m *rolloutMachine) { m.Session.UpgradeV1 = false }), RolloutDecisionAttention, UpgradeBlockNoSupport},
		{"比目标还新", oldMachine(2, func(m *rolloutMachine) { m.Session.BuildSerial = 200 }), RolloutDecisionSkip, UpgradeBlockSerialNotNewer},
	}
	for _, c := range cases {
		p := planRollout(rolloutIn(soaked, c.m))
		if d, r := decisionOf(t, p, 2); d != c.decision || r != c.why {
			t.Fatalf("%s：得到 %s/%s，要 %s/%s", c.name, d, r, c.decision, c.why)
		}
	}
}

func TestRolloutExcludedAndBlocked(t *testing.T) {
	in := rolloutIn(oldMachine(1, onTarget(time.Hour)), oldMachine(2), oldMachine(3))
	in.Config.Excluded = map[uuid.UUID]string{rolloutID(2): "要下线"}
	p := planRollout(in)
	wantDecision(t, p, 2, RolloutDecisionSkip, "excluded")
	wantDecision(t, p, 3, RolloutDecisionSend, "")
	if p.Total != 2 {
		t.Fatalf("暂不升的不计入总数：total=%d", p.Total)
	}

	in = rolloutIn(oldMachine(1, onTarget(time.Hour)), oldMachine(2))
	in.MemBusy = true
	wantDecision(t, planRollout(in), 2, RolloutDecisionWait, "mem_busy")

	in = rolloutIn(oldMachine(1, onTarget(time.Hour)), oldMachine(2))
	in.BlockedBy = "old_round"
	p = planRollout(in)
	if p.State != RolloutBlocked || p.Reason != in.BlockedBy || len(p.Sends()) != 0 {
		t.Fatalf("外部阻塞：%+v", p)
	}

	in = rolloutIn(oldMachine(1, onTarget(time.Hour)), oldMachine(2))
	in.Target.Available, in.Target.Reason = false, UpgradeBlockWithdrawn
	p = planRollout(in)
	if p.State != RolloutBlocked || p.Reason != UpgradeBlockWithdrawn || len(p.Sends()) != 0 {
		t.Fatalf("目标撤回后不发：%+v", p)
	}
}

// 目标撤回后清单读不出产物、没有摘要可比：已在目标上的机器按序号认，照样计数、照样看故障证据，但整体不发时不退回。
func TestRolloutWithdrawnTargetStillCountsMachinesOnIt(t *testing.T) {
	in := rolloutIn(
		oldMachine(1, onTarget(time.Hour)),
		oldMachine(2, onTarget(5*time.Minute), func(m *rolloutMachine) { m.FailedNodes = 1 }),
		oldMachine(3),
	)
	in.Target = PdndTarget{Version: "v2026.10.21", Serial: 100, Reason: UpgradeBlockWithdrawn}
	p := planRollout(in)
	if p.State != RolloutBlocked || p.OnTarget != 2 || p.Soaked != 1 {
		t.Fatalf("撤回后在目标上的机器照样计数：state=%s on_target=%d soaked=%d", p.State, p.OnTarget, p.Soaked)
	}
	wantDecision(t, p, 1, RolloutDecisionOnTarget, "")
	wantDecision(t, p, 3, RolloutDecisionSkip, UpgradeBlockWithdrawn)
	if f := p.Faulty(); len(f) != 1 || f[0].Reason != "nodes_failed" || f[0].Revert {
		t.Fatalf("节点起不来仍是证据，但整体不发时不退回：%+v", f)
	}

	// 旧轮次还在时同样不退回（两套调度不同时动同一批机器）
	in = rolloutIn(oldMachine(2, onTarget(5*time.Minute), func(m *rolloutMachine) { m.FailedNodes = 1 }), oldMachine(3))
	in.BlockedBy = "old_round"
	if f := planRollout(in).Faulty(); len(f) != 1 || f[0].Revert {
		t.Fatalf("旧轮次在时不退回：%+v", f)
	}
}

func TestRolloutDoneIgnoresOfflineMachines(t *testing.T) {
	p := planRollout(rolloutIn(oldMachine(1, onTarget(time.Hour)), oldMachine(2, onTarget(0)), oldMachine(3, offline(48*time.Hour))))
	if p.State != RolloutDone || p.OnTarget != 2 || p.Total != 3 {
		t.Fatalf("在线的都到目标就是 done：%+v", p)
	}
}
