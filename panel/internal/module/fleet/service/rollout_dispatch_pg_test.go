package service

// 节点端收敛下发（rollout_dispatch.go）的 PostgreSQL 集成测试。下发在事务提交后的钩子里，所以这里真提交：
// 服务器、机器、任务都是真的行，会话事实与下发用桩。用例结束删掉自己建的行、还原 fleet_rollout。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const rolloutOldSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// newRolloutEnvCommitted 同 newRolloutEnv，但不包回滚事务，桩允许下发。
func newRolloutEnvCommitted(t *testing.T) (*rolloutEnv, context.Context) {
	t.Helper()
	e, ctx := buildRolloutEnv(t, true)
	e.servers.dispatch = true
	t.Cleanup(func() {
		e.servers.mu.Lock()
		ids := make([]uuid.UUID, 0, len(e.servers.known))
		for id := range e.servers.known {
			ids = append(ids, id)
		}
		e.servers.mu.Unlock()
		// 任务随机器级联删；机器行对服务器是 RESTRICT，先删机器
		for _, q := range []string{`DELETE FROM server_instances WHERE server_id IN ?`, `DELETE FROM servers WHERE id IN ?`} {
			if len(ids) > 0 {
				if err := e.exec(ctx, q, ids); err != nil {
					t.Errorf("清理 %q: %v", q, err)
				}
			}
		}
		if err := e.exec(ctx, `UPDATE fleet_rollout SET mode = 'observe', follow = true, target_manifest_sha = NULL,
			target_version = NULL, target_serial = NULL, target_since = NULL, pilots = '{}'`); err != nil {
			t.Errorf("还原 fleet_rollout: %v", err)
		}
	})
	return e, ctx
}

// liveMachine 建一台真的服务器行与机器行（任务的外键要它们），登记成在线、就绪、跑着旧版、能升也能经通道退回。
func (e *rolloutEnv) liveMachine(t *testing.T, ctx context.Context, name string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	name = name + "-" + id.String()[24:]
	if err := e.exec(ctx, `INSERT INTO servers (id, name, status) VALUES (?, ?, 'ready')`, id, name); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, id, id); err != nil {
		t.Fatal(err)
	}
	old, version := rolloutOldSHA, "v-old"
	f := e.servers
	f.mu.Lock()
	defer f.mu.Unlock()
	f.known[id] = true
	f.instances = append(f.instances, RolloutInstance{ServerID: id, InstanceID: id, ServerName: name, Ready: true})
	f.sessions[id] = []SessionUpgradeInfo{{
		SessionID: "sess-" + name, InstanceID: id, UpgradeV1: true, RevertV1: true,
		BuildSerial: 1, Arch: "amd64", AgentVersion: &version, BinarySHA256: &old,
	}}
	return id
}

// arrive 让这台机器升到了目标：在途的任务记成功，会话换成目标版本的摘要与序号。
func (e *rolloutEnv) arrive(t *testing.T, ctx context.Context, id uuid.UUID, version string, serial uint64) {
	t.Helper()
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET status = 'succeeded', finished_at = ?
		WHERE instance_id = ? AND status IN ('sent', 'staged')`, e.now, id); err != nil {
		t.Fatal(err)
	}
	sha := distSum([]byte("amd64 " + version))
	e.session(id, func(si *SessionUpgradeInfo) { si.BinarySHA256, si.BuildSerial = &sha, serial })
}

func (e *rolloutEnv) session(id uuid.UUID, change func(*SessionUpgradeInfo)) {
	e.servers.mu.Lock()
	defer e.servers.mu.Unlock()
	change(&e.servers.sessions[id][0])
}

// sentTo 是发给各台机器的指令里符合 pick 的那些的机器 id，按发出的先后。
func (e *rolloutEnv) sentTo(pick func(UpgradeCommand) bool) []uuid.UUID {
	e.servers.mu.Lock()
	defer e.servers.mu.Unlock()
	var out []uuid.UUID
	for _, s := range e.servers.sent {
		if pick(s.cmd) {
			out = append(out, s.instanceID)
		}
	}
	return out
}

func (e *rolloutEnv) auditCount(action string) int {
	n := 0
	for _, ev := range e.audit.events {
		if ev.Action == action {
			n++
		}
	}
	return n
}

func sameIDs(got []uuid.UUID, want ...uuid.UUID) bool {
	if len(got) != len(want) {
		return false
	}
	seen := make(map[uuid.UUID]int, len(got))
	for _, id := range got {
		seen[id]++
	}
	for _, id := range want {
		seen[id]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// 开着下发：先只给试点发一台，它稳定后才放开下一批；发的始终是定下的目标包（归档里的），不是安装目录里后来换上的；
// 总开关拨回 observe 就不再发。
func TestRolloutTickSendsWhenOn(t *testing.T) {
	e, ctx := newRolloutEnvCommitted(t)
	sha100 := e.publish(t, "v100", 100)
	manifest100, err := os.ReadFile(filepath.Join(e.dist, PdndManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := e.liveMachine(t, ctx, "send-a"), e.liveMachine(t, ctx, "send-b"), e.liveMachine(t, ctx, "send-c")
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn), Pilots: &[]uuid.UUID{c}})
	upgrades := func() []uuid.UUID { return e.sentTo(func(cmd UpgradeCommand) bool { return !cmd.Revert }) }

	// 第一拍：跟随把 v100 定为目标，只给试点 c 发
	e.tick(t, ctx)
	if got := upgrades(); !sameIDs(got, c) {
		t.Fatalf("第一拍应只给试点发：%v（试点 %s）", got, c)
	}
	cmd := e.servers.sent[0].cmd
	if string(cmd.Manifest) != string(manifest100) || len(cmd.Signature) == 0 || cmd.JobID == uuid.Nil ||
		!strings.Contains(cmd.BinaryURL, "/pdnd/bin/"+PdndArtifactAMD64) || !strings.HasSuffix(cmd.BinaryURL, "?manifest="+sha100) {
		t.Fatalf("指令应带目标包的清单、签名与按清单摘要取程序的地址：%+v", cmd)
	}
	var status string
	var serial int64
	var system bool
	if err := e.row(ctx, `SELECT status, target_serial, created_by IS NULL FROM server_instance_upgrades WHERE id = ?`, cmd.JobID).
		Scan(&status, &serial, &system); err != nil || status != UpgradeSent || serial != 100 || !system {
		t.Fatalf("任务应是在途、目标序号 100、没有发起人：%s %d %v %v", status, serial, system, err)
	}
	if n := e.auditCount("server.upgrade_requested"); n != 1 || e.audit.events[len(e.audit.events)-1].Data["source"] != "rollout" {
		t.Fatalf("下发留一条带 source = rollout 的审计：%d 条", n)
	}

	// 试点的任务还在途：下一拍不发第二台。期间不再跟随，安装目录换成了更新的包
	e.update(t, ctx, RolloutPatch{Follow: rolloutPtr(false)})
	e.publish(t, "v200", 200)
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	if got := upgrades(); len(got) != 1 {
		t.Fatalf("试点没稳定前不该发第二台：%v", got)
	}

	// 试点升完、稳定满 10 分钟：放量上限 1 + 4×1，另外两台一起发，发的还是 v100
	e.arrive(t, ctx, c, "v100", 100)
	e.now = e.now.Add(9 * time.Minute)
	e.tick(t, ctx)
	if got := upgrades(); len(got) != 1 {
		t.Fatalf("试点稳定不满 10 分钟不该放量：%v", got)
	}
	e.now = e.now.Add(2 * time.Minute)
	e.tick(t, ctx)
	if got := upgrades(); !sameIDs(got, c, a, b) {
		t.Fatalf("试点稳定后应给其余两台发：%v", got)
	}
	for _, s := range e.servers.sent[1:] {
		if string(s.cmd.Manifest) != string(manifest100) || !strings.HasSuffix(s.cmd.BinaryURL, "?manifest="+sha100) {
			t.Fatalf("安装目录换了包，发的仍应是定下的目标 v100：%s", s.cmd.BinaryURL)
		}
	}

	// 拨回 observe：新来的机器只判定、不发；再拨回 on 才发
	d := e.liveMachine(t, ctx, "send-d")
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutObserve)})
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	if got := upgrades(); len(got) != 3 {
		t.Fatalf("observe 不该下发：%v", got)
	}
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn)})
	e.tick(t, ctx)
	if got := upgrades(); !sameIDs(got, c, a, b, d) {
		t.Fatalf("拨回 on 后应给新机器发：%v", got)
	}
}

// 试点升完节点起不来：停发（记 error）、不给别的机器发，把它经通道退回一次；退不了的不每拍去试；
// 人把它排除后接着发。
func TestRolloutTickRevertsBrokenPilotWhenHalted(t *testing.T) {
	e, ctx := newRolloutEnvCommitted(t)
	core, logs := observer.New(zap.InfoLevel)
	ctx = plog.With(ctx, zap.New(core))
	e.publish(t, "v100", 100)
	a, b := e.liveMachine(t, ctx, "halt-a"), e.liveMachine(t, ctx, "halt-b")
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn), Pilots: &[]uuid.UUID{a}})
	e.tick(t, ctx)
	e.arrive(t, ctx, a, "v100", 100)
	upgrades := func() []uuid.UUID { return e.sentTo(func(cmd UpgradeCommand) bool { return !cmd.Revert }) }
	reverts := func() []uuid.UUID { return e.sentTo(func(cmd UpgradeCommand) bool { return cmd.Revert }) }
	if got := upgrades(); !sameIDs(got, a) {
		t.Fatalf("应先给试点发：%v", got)
	}

	// 升完两分钟，试点的节点起不来；它自检报回退副本没有了（该有）：停发，但现在退不了，不建退回任务、不留审计
	e.servers.mu.Lock()
	e.servers.instances[0].FailedNodes = 1
	e.servers.mu.Unlock()
	e.session(a, func(si *SessionUpgradeInfo) {
		si.PreflightV1 = true
		si.Report = UpgradePreflight{Process: "clear", Backup: "missing"}
	})
	for range 2 {
		e.now = e.now.Add(time.Minute)
		e.session(a, func(si *SessionUpgradeInfo) { si.Report.Received = e.now })
		e.tick(t, ctx)
	}
	if v := e.status(t, ctx); v.Plan.State != RolloutHalted || len(upgrades()) != 1 || len(reverts()) != 0 || e.auditCount("server.revert_requested") != 0 {
		t.Fatalf("退不了的不该每拍去试：state=%s 升级 %d 退回 %d 审计 %d", v.Plan.State, len(upgrades()), len(reverts()), e.auditCount("server.revert_requested"))
	}
	if n := logs.FilterMessage("节点收敛停发").FilterLevelExact(zap.ErrorLevel).Len(); n != 1 {
		t.Fatalf("停发应记一行 error（结论没变不重复记）：%d 行", n)
	}

	// 副本核得过了（这里用不带自检的旧节点口径）：退回一次
	e.session(a, func(si *SessionUpgradeInfo) { si.PreflightV1 = false })
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	if got := reverts(); !sameIDs(got, a) {
		t.Fatalf("停发时应把节点起不来的试点退回：%v", got)
	}
	var kind, status, toSHA string
	if err := e.row(ctx, `SELECT kind, status, target_sha256 FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, a).
		Scan(&kind, &status, &toSHA); err != nil || kind != "revert" || status != UpgradeSent || toSHA != rolloutOldSHA {
		t.Fatalf("应有一条在途的退回任务，退回到升级前的那一版：%s %s %s %v", kind, status, toSHA, err)
	}
	// 退回在途、退回成功之后都不再发第二次，也不给别的机器发升级
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET status = 'succeeded', finished_at = ? WHERE instance_id = ? AND kind = 'revert'`, e.now, a); err != nil {
		t.Fatal(err)
	}
	old := rolloutOldSHA
	e.session(a, func(si *SessionUpgradeInfo) { si.BinarySHA256, si.BuildSerial = &old, 1 })
	e.servers.mu.Lock()
	e.servers.instances[0].FailedNodes = 0
	e.servers.mu.Unlock()
	e.now = e.now.Add(time.Hour)
	e.tick(t, ctx)
	v := e.status(t, ctx)
	if v.Plan.State != RolloutHalted || len(reverts()) != 1 || len(upgrades()) != 1 {
		t.Fatalf("退回过的试点一直是证据，停发不解除：state=%s 升级 %d 退回 %d", v.Plan.State, len(upgrades()), len(reverts()))
	}
	for _, m := range v.Plan.Machines {
		if m.InstanceID == a && (m.Decision != RolloutDecisionFaulty || m.Reason != "reverted") {
			t.Fatalf("退回过的机器应是 faulty / reverted：%+v", m)
		}
	}

	// 人查明是这台机器自己的事，把它排除：接着给下一台发，不再给它发
	if err := e.svc.ExcludeRollout(ctx, a, "这台机器自己的事"); err != nil {
		t.Fatal(err)
	}
	e.tick(t, ctx)
	if got := upgrades(); !sameIDs(got, a, b) {
		t.Fatalf("排除后应接着给下一台发：%v", got)
	}

	// 之后人把它放回名单、手动又升到了这个目标并且起得来：以后来这次升级为准，不再凭更早的那次退回当证据
	if err := e.svc.IncludeRollout(ctx, a); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(time.Minute)
	target := distSum([]byte("amd64 v100"))
	if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
		(server_id, instance_id, kind, target_version, target_serial, target_sha256, from_version, from_sha256, status, created_at, finished_at, deadline_at)
		VALUES (?, ?, 'upgrade', 'v100', 100, ?, 'v-old', ?, 'succeeded', ?, ?, ?)`,
		a, a, target, rolloutOldSHA, e.now, e.now, e.now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.session(a, func(si *SessionUpgradeInfo) { si.BinarySHA256, si.BuildSerial = &target, 100 })
	v = e.status(t, ctx)
	for _, m := range v.Plan.Machines {
		if m.InstanceID == a && m.Decision != RolloutDecisionOnTarget {
			t.Fatalf("退回之后又升上来的机器应算在目标上：%+v", m)
		}
	}
	if v.Plan.State == RolloutHalted {
		t.Fatalf("证据已被后来的升级取代，不该还停着：%+v", v.Plan)
	}
}

// brokenOnTarget 让这台机器看起来是「经在线升级到了目标、两分钟前装好、节点起不来」：插一条成功的升级任务，会话换成目标版本。
func (e *rolloutEnv) brokenOnTarget(t *testing.T, ctx context.Context, id uuid.UUID, version string, serial uint64) {
	t.Helper()
	sha := distSum([]byte("amd64 " + version))
	if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
		(server_id, instance_id, kind, target_version, target_serial, target_sha256, from_version, from_sha256, status, created_at, finished_at, deadline_at)
		VALUES (?, ?, 'upgrade', ?, ?, ?, 'v-old', ?, 'succeeded', ?, ?, ?)`,
		id, id, version, serial, sha, rolloutOldSHA, e.now.Add(-3*time.Minute), e.now.Add(-2*time.Minute), e.now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.session(id, func(si *SessionUpgradeInfo) { si.BinarySHA256, si.BuildSerial = &sha, serial })
	e.servers.mu.Lock()
	defer e.servers.mu.Unlock()
	for i := range e.servers.instances {
		if e.servers.instances[i].InstanceID == id {
			e.servers.instances[i].FailedNodes = 1
		}
	}
}

// 退回和升级一样在锁里重算：拿着一份过时的结论（当时开着下发、判了要退回）去执行时，总开关已经关了就什么都不做；
// 机器已经不在那个目标上了也不退。
func TestRolloutActRechecksBeforeRevert(t *testing.T) {
	e, ctx := newRolloutEnvCommitted(t)
	e.publish(t, "v100", 100)
	a := e.liveMachine(t, ctx, "stale-a")
	e.liveMachine(t, ctx, "stale-b")
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutObserve), Target: rolloutPtr(RolloutTargetCurrent)})
	e.now = e.now.Add(10 * time.Minute)
	e.brokenOnTarget(t, ctx, a, "v100", 100)
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn)})
	stale := e.status(t, ctx)
	if f := stale.Plan.Faulty(); stale.Plan.State != RolloutHalted || len(f) != 1 || !f[0].Revert {
		t.Fatalf("前提：停发并判了要退回：state=%s %+v", stale.Plan.State, f)
	}
	reverts := func() []uuid.UUID { return e.sentTo(func(cmd UpgradeCommand) bool { return cmd.Revert }) }

	// 结论算出来之后总开关被关了，或拨回了只判定
	for _, mode := range []string{RolloutOff, RolloutObserve} {
		e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(mode)})
		if err := e.svc.actRollout(ctx, stale); err != nil {
			t.Fatal(err)
		}
		if got := reverts(); len(got) != 0 {
			t.Fatalf("总开关已是 %s，不该再退回：%v", mode, got)
		}
	}

	// 开关还开着，但这台机器在结论算出来之后被人升到了另一个版本：不退
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn)})
	other := distSum([]byte("amd64 v300"))
	if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
		(server_id, instance_id, kind, target_version, target_serial, target_sha256, from_version, from_sha256, status, created_at, finished_at, deadline_at)
		VALUES (?, ?, 'upgrade', 'v300', 300, ?, 'v100', ?, 'succeeded', ?, ?, ?)`,
		a, a, other, distSum([]byte("amd64 v100")), e.now.Add(-time.Minute), e.now, e.now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.session(a, func(si *SessionUpgradeInfo) { si.BinarySHA256, si.BuildSerial = &other, 300 })
	if err := e.svc.actRollout(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got := reverts(); len(got) != 0 {
		t.Fatalf("机器已不在那个目标上，不该把它现在的版本退掉：%v", got)
	}
}

// 停发时要退回的机器超过一次批量的上限（50 台）也都退，不截断。
func TestRolloutRevertsMoreThanOneBatch(t *testing.T) {
	e, ctx := newRolloutEnvCommitted(t)
	e.publish(t, "v100", 100)
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutObserve), Target: rolloutPtr(RolloutTargetCurrent)})
	e.now = e.now.Add(10 * time.Minute)
	const n = UpgradeBatchMax + 1
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = e.liveMachine(t, ctx, "many")
		e.brokenOnTarget(t, ctx, ids[i], "v100", 100)
	}
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOn)})
	e.tick(t, ctx)
	if got := e.sentTo(func(cmd UpgradeCommand) bool { return cmd.Revert }); !sameIDs(got, ids...) {
		t.Fatalf("%d 台都该退回，实际退了 %d 台", n, len(got))
	}
	e.tick(t, ctx)
	if got := e.sentTo(func(UpgradeCommand) bool { return true }); len(got) != n {
		t.Fatalf("下一拍不该再发任何指令：%d 条", len(got))
	}
}
