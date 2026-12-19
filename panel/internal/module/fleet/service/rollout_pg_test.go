package service

// 节点端收敛接线（rollout.go）的 PostgreSQL 集成测试：设置真落库，服务器与会话事实用桩。判定规则本身在 rollout_plan_test.go。

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/fleet/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// rolloutSent 是桩收到的一条下发。
type rolloutSent struct {
	serverID, instanceID uuid.UUID
	cmd                  UpgradeCommand
}

// rolloutServers 是收敛用例的 Servers 桩：给机器与会话事实；dispatch 为假（只判定的用例）时 SendUpgrade 被调到就判失败，
// 为真时记下指令并回成功。
type rolloutServers struct {
	t  *testing.T
	mu sync.Mutex
	// instances、sessions 是 node 会给的事实；known 是存在的服务器
	instances []RolloutInstance
	sessions  map[uuid.UUID][]SessionUpgradeInfo
	known     map[uuid.UUID]bool
	// onInstances 非 nil 时每次读机器事实先调它（第几次，从 1 起），返回的错误原样给出去
	onInstances func(n int) error
	calls       int
	dispatch    bool
	sent        []rolloutSent
}

func (f *rolloutServers) RolloutInstances(context.Context) ([]RolloutInstance, error) {
	f.mu.Lock()
	f.calls++
	n, hook := f.calls, f.onInstances
	out := append([]RolloutInstance(nil), f.instances...)
	f.mu.Unlock()
	if hook != nil {
		if err := hook(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (f *rolloutServers) UpgradeServers(_ context.Context, ids []uuid.UUID) ([]UpgradeServer, error) {
	var out []UpgradeServer
	for _, id := range ids {
		if f.known[id] {
			out = append(out, UpgradeServer{ID: id, Ready: true})
		}
	}
	return out, nil
}

func (f *rolloutServers) RetiredInstances(context.Context, []uuid.UUID) (map[uuid.UUID]bool, error) {
	return map[uuid.UUID]bool{}, nil
}

func (f *rolloutServers) UpgradeSessions(serverID uuid.UUID) []SessionUpgradeInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SessionUpgradeInfo(nil), f.sessions[serverID]...)
}

func (f *rolloutServers) SendUpgrade(serverID, instanceID uuid.UUID, cmd UpgradeCommand) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.dispatch {
		f.t.Errorf("只判定的用例不该给 %s 下发", serverID)
		return false
	}
	f.sent = append(f.sent, rolloutSent{serverID: serverID, instanceID: instanceID, cmd: cmd})
	return true
}

func (f *rolloutServers) ServerChanged(context.Context, uuid.UUID) {}
func (f *rolloutServers) InstallBaseURL(context.Context) string    { return "" }

// addMachine 加一台就绪、在线、跑着旧版、能升的单机服务器（实例 id = 服务器 id）。
func (f *rolloutServers) addMachine(name string) uuid.UUID {
	id := uuid.Must(uuid.NewV7())
	old := strings.Repeat("b", 64)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.known[id] = true
	f.instances = append(f.instances, RolloutInstance{ServerID: id, InstanceID: id, ServerName: name, Ready: true})
	f.sessions[id] = []SessionUpgradeInfo{{InstanceID: id, UpgradeV1: true, BuildSerial: 1, Arch: "amd64", BinarySHA256: &old}}
	return id
}

// rolloutAudit 记下写过的审计。
type rolloutAudit struct {
	events []auditsvc.Event
	// onWrite 在写审计时调（此刻在落设置的事务里），用例拿它看事务期间的状态
	onWrite func()
}

func (a *rolloutAudit) Write(_ context.Context, e auditsvc.Event) error {
	if a.onWrite != nil {
		a.onWrite()
	}
	a.events = append(a.events, e)
	return nil
}

type rolloutEnv struct {
	svc     *Service
	servers *rolloutServers
	audit   *rolloutAudit
	// dist 是面板托管节点包的安装目录；round 是旧节点轮次状态文件的路径（缺省不存在）
	dist, round string
	// now 是 service 看到的时刻（固定值，用例自己往后拨）
	now   time.Time
	exec  func(ctx context.Context, q string, args ...any) error
	row   func(ctx context.Context, q string, args ...any) *sql.Row
	stamp time.Time
}

// newRolloutEnv 跑在回滚事务里：fleet_rollout 那一行改了什么，用例结束都还原。
func newRolloutEnv(t *testing.T) (*rolloutEnv, context.Context) {
	t.Helper()
	return buildRolloutEnv(t, false)
}

// buildRolloutEnv：committed 为假时 ctx 带一个用例结束就回滚的事务；为真时不带（真提交，清理由调用方负责）。
func buildRolloutEnv(t *testing.T, committed bool) (*rolloutEnv, context.Context) {
	t.Helper()
	d := testkit.DB(t)
	root := t.TempDir()
	e := &rolloutEnv{
		servers: &rolloutServers{t: t, sessions: map[uuid.UUID][]SessionUpgradeInfo{}, known: map[uuid.UUID]bool{}},
		audit:   &rolloutAudit{},
		dist:    filepath.Join(root, "pdnd-dist"),
		round:   filepath.Join(root, "round.env"),
		now:     rolloutNoon,
		exec:    func(ctx context.Context, q string, args ...any) error { return d.Conn(ctx).Exec(q, args...).Error },
		row:     func(ctx context.Context, q string, args ...any) *sql.Row { return d.Conn(ctx).Raw(q, args...).Row() },
		stamp:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := os.Mkdir(e.dist, 0o700); err != nil {
		t.Fatal(err)
	}
	e.svc = New(repo.New(d), tx.NewManager(d), nil)
	e.svc.audit = e.audit
	e.svc.now = func() time.Time { return e.now }
	e.svc.UseServers(e.servers)
	e.svc.UsePdndDist(e.dist, "https://panel.example.test")
	e.svc.rollout.roundEnv = e.round
	e.svc.rollout.memUsage = func() (uint64, uint64, bool) { return 0, 0, false }
	if committed {
		return e, context.Background()
	}
	return e, testkit.TxCtx(t, d)
}

// publish 把安装目录换成这一版的节点包（清单、签名、两个架构的程序），返回清单摘要。
// 每次把清单的修改时间往后拨：清单按（大小、修改时间）缓存，同大小的两版在同一个时钟滴答里写下会读到旧的。
func (e *rolloutEnv) publish(t *testing.T, version string, serial uint64) string {
	t.Helper()
	amd64, arm64 := []byte("amd64 "+version), []byte("arm64 "+version)
	manifest := manifestJSON(version, serial, map[string][2]string{
		"linux-amd64": {PdndArtifactAMD64, distSum(amd64)},
		"linux-arm64": {PdndArtifactARM64, distSum(arm64)},
	})
	files := map[string][]byte{
		PdndArtifactAMD64: amd64, PdndArtifactARM64: arm64, PdndManifestFile: manifest, PdndSignatureFile: validSig(),
	}
	writeDist(t, e.dist, files)
	e.stamp = e.stamp.Add(time.Minute)
	for name := range files {
		if err := os.Chtimes(filepath.Join(e.dist, name), e.stamp, e.stamp); err != nil {
			t.Fatal(err)
		}
	}
	return manifestID(manifest)
}

func (e *rolloutEnv) status(t *testing.T, ctx context.Context) RolloutView {
	t.Helper()
	v, err := e.svc.RolloutStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (e *rolloutEnv) tick(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := e.svc.RolloutTick(ctx); err != nil {
		t.Fatal(err)
	}
}

func (e *rolloutEnv) update(t *testing.T, ctx context.Context, p RolloutPatch) {
	t.Helper()
	if err := e.svc.UpdateRollout(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func (e *rolloutEnv) jobCount(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM server_instance_upgrades`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func rolloutPtr[T any](v T) *T { return &v }

// 缺省跟随（xiaobai 12-19：有新的节点版本就自己跟上）：面板机上出现序号更高的包，下一拍它就是目标、target_since 更新；
// 序号不高于当前目标的包不换目标。关掉跟随后目标不动，要人 --target current 指定。
func TestRolloutTickFollow(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	if cfg := e.status(t, ctx).Config; !cfg.Follow || cfg.Mode != RolloutObserve || cfg.TargetManifestSHA != "" {
		t.Fatalf("迁移种下的缺省应是 observe、跟随、没有目标：%+v", cfg)
	}
	wantTarget := func(step, sha, version string, serial uint64, since time.Time) {
		t.Helper()
		cfg := e.status(t, ctx).Config
		if cfg.TargetManifestSHA != sha || cfg.TargetVersion != version || cfg.TargetSerial != serial || !cfg.TargetSince.Equal(since) {
			t.Fatalf("%s：目标应是 %s 序号 %d 定于 %s，实际 %+v", step, version, serial, since, cfg)
		}
	}

	// 还没有包：没有目标，也不报错
	e.tick(t, ctx)
	if v := e.status(t, ctx); v.Config.TargetManifestSHA != "" || v.Plan.State != RolloutIdle {
		t.Fatalf("没有包时不该有目标：%+v", v)
	}

	first := e.now
	sha100 := e.publish(t, "v100", 100)
	e.tick(t, ctx)
	wantTarget("第一个包", sha100, "v100", 100, first)
	if _, err := os.Stat(filepath.Join(e.dist+"-versions", sha100, PdndManifestFile)); err != nil {
		t.Fatalf("定为目标的包应已归档：%v", err)
	}
	if n := len(e.audit.events); n != 1 || e.audit.events[0].Action != "server.rollout_changed" || e.audit.events[0].Data["source"] != "follow" {
		t.Fatalf("自动跟随应留一条审计：%+v", e.audit.events)
	}

	// 同一个包再过一拍：不重新定目标（重定会把失败与退避记录清零）
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	wantTarget("同一个包", sha100, "v100", 100, first)

	// 序号更低、序号相同但内容不同的包：都不换
	e.publish(t, "v090", 90)
	e.tick(t, ctx)
	wantTarget("序号更低的包", sha100, "v100", 100, first)
	e.publish(t, "v100b", 100)
	e.tick(t, ctx)
	wantTarget("序号相同的另一个包", sha100, "v100", 100, first)

	// 序号更高：换目标，target_since 是这一拍
	e.now = e.now.Add(time.Minute)
	second := e.now
	sha200 := e.publish(t, "v200", 200)
	e.tick(t, ctx)
	wantTarget("序号更高的包", sha200, "v200", 200, second)
	if n := len(e.audit.events); n != 2 {
		t.Fatalf("只有两次换目标各留一条审计，实际 %d 条", n)
	}

	// 关掉跟随：更高、更低的包都不动目标
	e.update(t, ctx, RolloutPatch{Follow: rolloutPtr(false)})
	e.now = e.now.Add(time.Minute)
	sha300 := e.publish(t, "v300", 300)
	e.tick(t, ctx)
	wantTarget("关掉跟随后的新包", sha200, "v200", 200, second)
	e.publish(t, "v150", 150)
	e.tick(t, ctx)
	wantTarget("关掉跟随后的旧包", sha200, "v200", 200, second)

	// 总开关关着：开着跟随也不跟（off 是什么都不动）；重新打开后的第一拍跟上
	e.update(t, ctx, RolloutPatch{Follow: rolloutPtr(true), Mode: rolloutPtr(RolloutOff)})
	e.publish(t, "v300", 300)
	e.now = e.now.Add(time.Minute)
	e.tick(t, ctx)
	wantTarget("关着总开关时的新包", sha200, "v200", 200, second)
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutObserve)})
	e.tick(t, ctx)
	wantTarget("重新打开后的第一拍", sha300, "v300", 300, e.now)
	e.update(t, ctx, RolloutPatch{Follow: rolloutPtr(false)})

	// 要人指定：current 就是面板现在托管的那个，哪怕序号更低
	e.publish(t, "v300", 300)
	e.now = e.now.Add(time.Minute)
	e.update(t, ctx, RolloutPatch{Target: rolloutPtr(RolloutTargetCurrent)})
	wantTarget("指定 current", sha300, "v300", 300, e.now)
	e.update(t, ctx, RolloutPatch{Target: rolloutPtr(RolloutTargetNone)})
	if cfg := e.status(t, ctx).Config; cfg.TargetManifestSHA != "" || cfg.TargetSerial != 0 {
		t.Fatalf("none 应清空目标：%+v", cfg)
	}
}

// 把面板托管的包定为目标时，从读包、归档到设置落库全程挡住撤回（publication 读锁）：中途放开的话，
// 撤回可以插在「归档完」与「写进设置」之间，已撤回的版本被写成目标，跟随只认更高的序号，收敛就一直卡在它上面。
func TestRolloutTargetWriteExcludesWithdraw(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	writes, unguarded := 0, 0
	e.audit.onWrite = func() {
		writes++
		// 撤回要的是写锁：此刻拿得到，说明落设置时没挡住撤回
		if e.svc.publication.TryLock() {
			e.svc.publication.Unlock()
			unguarded++
		}
	}
	e.publish(t, "v100", 100)
	e.tick(t, ctx)
	e.update(t, ctx, RolloutPatch{Target: rolloutPtr(RolloutTargetCurrent)})
	if writes != 2 || unguarded != 0 {
		t.Fatalf("自动跟随与手工指定各落一次目标，都该挡住撤回：落了 %d 次，其中 %d 次没挡", writes, unguarded)
	}
}

// observe：结论里有要发的机器，但一条任务都不建、不下发（下发会让 rolloutServers.SendUpgrade 判失败）。
func TestRolloutTickObserveCreatesNoJobs(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	e.publish(t, "v100", 100)
	a, b := e.servers.addMachine("obs-a"), e.servers.addMachine("obs-b")
	before := e.jobCount(t, ctx)
	for range 3 {
		e.tick(t, ctx)
		e.now = e.now.Add(time.Minute)
	}
	v := e.status(t, ctx)
	sends := v.Plan.Sends()
	// 还没有一台稳定：放量上限是 1，另一台等
	if v.Plan.State != RolloutRolling || v.Plan.Total != 2 || len(sends) != 1 || (sends[0].ServerID != a && sends[0].ServerID != b) {
		t.Fatalf("应判定给一台发：%+v", v.Plan)
	}
	if n := e.jobCount(t, ctx); n != before {
		t.Fatalf("只判定不下发，不该建任务：%d → %d 条", before, n)
	}
}

// 旧的节点轮次还在进行（round.env 在）：结论是 blocked，能发的机器都在等。
func TestRolloutBlockedWhileOldRoundRuns(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	e.publish(t, "v100", 100)
	e.servers.addMachine("blk-a")
	e.tick(t, ctx)
	if v := e.status(t, ctx); v.Plan.State != RolloutRolling || len(v.Plan.Sends()) != 1 {
		t.Fatalf("轮次不在时应能发：%+v", v.Plan)
	}
	if err := os.WriteFile(e.round, []byte("VERSION=v099\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.tick(t, ctx)
	v := e.status(t, ctx)
	if v.Plan.State != RolloutBlocked || v.Plan.Reason != rolloutBlockedOldRound || len(v.Plan.Sends()) != 0 {
		t.Fatalf("轮次在时应是 blocked：%+v", v.Plan)
	}
	if m := v.Plan.Machines[0]; m.Decision != RolloutDecisionWait || m.Reason != "blocked" {
		t.Fatalf("能发的机器应在等：%+v", m)
	}
}

// 结论不变的拍不重复记日志；摘要（状态、原因、计数、要发的机器）变了才记一行。
func TestRolloutTickLogsOnlyOnChange(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	core, logs := observer.New(zap.InfoLevel)
	ctx = plog.With(ctx, zap.New(core))
	e.publish(t, "v100", 100)
	id := e.servers.addMachine("log-a")
	lines := func() []observer.LoggedEntry { return logs.FilterMessage("节点收敛").All() }

	e.tick(t, ctx)
	e.tick(t, ctx)
	e.tick(t, ctx)
	got := lines()
	if len(got) != 1 {
		t.Fatalf("结论没变的三拍应只记一行，实际 %d 行", len(got))
	}
	f := got[0].ContextMap()
	if f["mode"] != RolloutObserve || f["state"] != RolloutRolling || f["target_version"] != "v100" || f["total"] != int64(1) || f["send"] != int64(1) {
		t.Fatalf("日志字段不对：%v", f)
	}
	if ids, ok := f["send_server_ids"].([]any); !ok || len(ids) != 1 || ids[0] != id.String() {
		t.Fatalf("日志应带要发的服务器 id：%v", f["send_server_ids"])
	}

	// 多了一台机器：计数变了，记第二行；再过一拍不记
	e.servers.addMachine("log-b")
	e.tick(t, ctx)
	e.tick(t, ctx)
	if got = lines(); len(got) != 2 || got[1].ContextMap()["total"] != int64(2) {
		t.Fatalf("计数变了应再记一行：%d 行", len(got))
	}
	// 状态变了（轮次文件出现）：记第三行
	if err := os.WriteFile(e.round, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.tick(t, ctx)
	e.tick(t, ctx)
	if got = lines(); len(got) != 3 || got[2].ContextMap()["state"] != RolloutBlocked {
		t.Fatalf("状态变了应再记一行：%d 行", len(got))
	}
}

// 设置的校验：写错的模式、目标、试点被拒，库里不变、不留审计；合法的修改只动给出的字段。
func TestUpdateRolloutValidation(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	// invalid 断言这次修改被校验拒绝，返回那个字段的说明。
	invalid := func(step, field string, p RolloutPatch) string {
		t.Helper()
		err := e.svc.UpdateRollout(ctx, p)
		if err == nil || errs.As(err).Code != errs.ValidationFailed || errs.As(err).Fields[field] == "" {
			t.Fatalf("%s：应是 %s 的校验错误，实际 %v", step, field, err)
		}
		return errs.As(err).Fields[field]
	}
	invalid("写错的模式", "mode", RolloutPatch{Mode: rolloutPtr("auto")})
	invalid("写错的目标", "target", RolloutPatch{Target: rolloutPtr("latest")})
	invalid("什么都没给", "rollout", RolloutPatch{})
	invalid("不存在的试点", "pilots", RolloutPatch{Pilots: &[]uuid.UUID{uuid.New()}})
	// 没有可用的包时指定 current：409，不是把空目标写进去
	current := RolloutTargetCurrent
	if err := e.svc.UpdateRollout(ctx, RolloutPatch{Target: &current}); err == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("没有包时 current 应回 409：%v", err)
	}
	if cfg := e.status(t, ctx).Config; cfg.Mode != RolloutObserve || len(e.audit.events) != 0 {
		t.Fatalf("被拒的修改不该落库、不留审计：%+v，审计 %d 条", cfg, len(e.audit.events))
	}

	// 合法的修改：只动给出的字段，updated_at 是这一刻，各留一条审计
	a, b := e.servers.addMachine("pilot-a"), e.servers.addMachine("pilot-b")
	e.now = e.now.Add(time.Hour)
	e.update(t, ctx, RolloutPatch{Mode: rolloutPtr(RolloutOff), Pilots: &[]uuid.UUID{b, a, b}})
	cfg := e.status(t, ctx).Config
	if cfg.Mode != RolloutOff || !cfg.Follow || len(cfg.Pilots) != 2 || cfg.Pilots[0] != b || cfg.Pilots[1] != a || !cfg.UpdatedAt.Equal(e.now) {
		t.Fatalf("修改后的设置不对：%+v", cfg)
	}
	e.update(t, ctx, RolloutPatch{Pilots: &[]uuid.UUID{}})
	if cfg = e.status(t, ctx).Config; cfg.Mode != RolloutOff || len(cfg.Pilots) != 0 {
		t.Fatalf("清空试点不该动别的字段：%+v", cfg)
	}
	if n := len(e.audit.events); n != 2 || e.audit.events[1].Action != "server.rollout_changed" {
		t.Fatalf("两次修改各留一条审计：%+v", e.audit.events)
	}
}

// 暂不升名单：加入（已在就更新原因）、移出、不存在的服务器、原因的长度；名单里的机器判成 skip / excluded。
func TestRolloutExcludeInclude(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	e.publish(t, "v100", 100)
	e.tick(t, ctx)
	// 名单的外键要真的服务器行
	var id uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status) VALUES ('rollout-excl', 'ready') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	old := strings.Repeat("b", 64)
	e.servers.known[id] = true
	e.servers.instances = []RolloutInstance{{ServerID: id, InstanceID: id, ServerName: "rollout-excl", Ready: true}}
	e.servers.sessions[id] = []SessionUpgradeInfo{{InstanceID: id, UpgradeV1: true, BuildSerial: 1, Arch: "amd64", BinarySHA256: &old}}

	if err := e.svc.ExcludeRollout(ctx, uuid.New(), "x"); err == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("不存在的服务器应回 404：%v", err)
	}
	for _, reason := range []string{"", "  ", strings.Repeat("字", 201)} {
		if err := e.svc.ExcludeRollout(ctx, id, reason); err == nil || errs.As(err).Fields["reason"] == "" {
			t.Fatalf("原因 %q 应被拒：%v", reason, err)
		}
	}
	if err := e.svc.ExcludeRollout(ctx, id, " 线路在修 "); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ExcludeRollout(ctx, id, strings.Repeat("字", 200)); err != nil {
		t.Fatal(err)
	}
	v := e.status(t, ctx)
	if v.Config.Excluded[id] != strings.Repeat("字", 200) || len(v.Config.Excluded) != 1 {
		t.Fatalf("已在名单里应更新原因：%v", v.Config.Excluded)
	}
	if m := v.Plan.Machines[0]; m.Decision != RolloutDecisionSkip || m.Reason != "excluded" || v.Plan.Total != 0 {
		t.Fatalf("名单里的机器不该发：%+v", v.Plan)
	}

	if err := e.svc.IncludeRollout(ctx, id); err != nil {
		t.Fatal(err)
	}
	if v = e.status(t, ctx); len(v.Config.Excluded) != 0 || len(v.Plan.Sends()) != 1 {
		t.Fatalf("移出后应照常判定：%+v", v.Plan)
	}
	before := len(e.audit.events)
	if err := e.svc.IncludeRollout(ctx, id); err != nil || len(e.audit.events) != before {
		t.Fatalf("本来不在名单里：不报错、不留审计（%v，审计 %d → %d）", err, before, len(e.audit.events))
	}
	// 跟随定目标 1 条 + 加入 2 条 + 移出 1 条
	if before != 4 || e.audit.events[1].ResourceID == nil || *e.audit.events[1].ResourceID != id {
		t.Fatalf("加入与移出各留一条带服务器 id 的审计：%+v", e.audit.events)
	}
}

// 目标定下后只认归档：安装目录换成别的包不影响目标，撤回目标版本后结论是 blocked。
func TestRolloutTargetReadsArchive(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	e.update(t, ctx, RolloutPatch{Follow: rolloutPtr(false)})
	e.publish(t, "v100", 100)
	e.update(t, ctx, RolloutPatch{Target: rolloutPtr(RolloutTargetCurrent)})
	e.servers.addMachine("arc-a")
	e.publish(t, "v200", 200)
	if v := e.status(t, ctx); v.Config.TargetVersion != "v100" || v.Plan.State != RolloutRolling || len(v.Plan.Sends()) != 1 {
		t.Fatalf("安装目录换版后目标仍是归档里的 v100：%+v", v)
	}
	if err := e.svc.WithdrawPdnd(ctx, "v100"); err != nil {
		t.Fatal(err)
	}
	if v := e.status(t, ctx); v.Plan.State != RolloutBlocked || v.Plan.Reason != UpgradeBlockWithdrawn || len(v.Plan.Sends()) != 0 {
		t.Fatalf("目标版本撤回后应停：%+v", v.Plan)
	}
	// 归档目录里的清单被换过（摘要对不上目录名）不当成目标
	sha := e.status(t, ctx).Config.TargetManifestSHA
	if got := e.svc.archivedTarget(ctx, strings.Repeat("0", 64)); got.Available || got.Reason != UpgradeBlockManifestMissing {
		t.Fatalf("没有这个归档：%+v", got)
	}
	if err := os.WriteFile(filepath.Join(e.dist+"-versions", sha, PdndManifestFile), manifestJSON("v999", 999, map[string][2]string{
		"linux-amd64": {PdndArtifactAMD64, strings.Repeat("a", 64)},
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.archivedTarget(ctx, sha); got.Available || got.Reason != UpgradeBlockManifestInvalid {
		t.Fatalf("清单摘要对不上目录名应判不合法：%+v", got)
	}
}

// RunRollout：先等启动延时，之后按节拍一拍一拍跑；一拍出错记 Warn 接着跑；ctx 结束就返回。
func TestRunRollout(t *testing.T) {
	e, ctx := newRolloutEnv(t)
	core, logs := observer.New(zap.WarnLevel)
	e.publish(t, "v100", 100)
	e.tick(t, ctx)

	const delay = 150 * time.Millisecond
	e.svc.rollout.startDelay, e.svc.rollout.interval = delay, 5*time.Millisecond
	runCtx, cancel := context.WithCancel(plog.With(ctx, zap.New(core)))
	defer cancel()
	var first time.Time
	e.servers.calls = 0
	// 第 1 拍出错、第 2 拍正常、第 3 拍时停：停在桩里（两次查库之间），不打断在途的查询
	e.servers.onInstances = func(n int) error {
		switch n {
		case 1:
			first = time.Now()
			return errors.New("读机器事实失败")
		case 3:
			cancel()
			return context.Canceled
		}
		return nil
	}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.svc.RunRollout(runCtx)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("ctx 结束后 RunRollout 没返回")
	}
	if first.Sub(start) < delay {
		t.Fatalf("第一拍应在启动延时之后：只等了 %s", first.Sub(start))
	}
	if e.servers.calls != 3 {
		t.Fatalf("出错的一拍之后应接着跑到第 3 拍，实际 %d 拍", e.servers.calls)
	}
	if warns := logs.FilterMessage("节点收敛这一拍失败").All(); len(warns) != 1 {
		t.Fatalf("出错的那一拍应记一条 Warn，实际 %d 条", len(warns))
	}

	// 启动延时里 ctx 结束：一拍都不跑
	e.servers.calls = 0
	e.svc.rollout.startDelay = time.Hour
	stopped, stop := context.WithCancel(ctx)
	stop()
	e.svc.RunRollout(stopped)
	if e.servers.calls != 0 {
		t.Fatal("启动延时里停下不该跑任何一拍")
	}
}
