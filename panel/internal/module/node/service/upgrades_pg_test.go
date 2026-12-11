package service

// 在线升级 service 的 PG 集成测试。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// fakeUpgradeSessions 实现 SessionControl，供升级下发与前置检查：每台服务器若干台连着的机器。
type fakeUpgradeSessions struct {
	mu     sync.Mutex
	info   map[uuid.UUID][]fleetsvc.SessionUpgradeInfo
	refuse map[uuid.UUID]bool // 键是机器 id
	// ensure 在机器上线时建它的 server_instances 行（真会话一定有，任务的外键要它）
	ensure func(serverID, instanceID uuid.UUID)
	sent   []sentUpgrade
}

type sentUpgrade struct {
	serverID, instanceID uuid.UUID
	cmd                  fleetsvc.UpgradeCommand
}

// upgradeSessions 建一个装配好的假会话管理器，机器上线时在库里补它的实例行。
func (e *invEnv) upgradeSessions(t *testing.T, ctx context.Context) *fakeUpgradeSessions {
	t.Helper()
	f := &fakeUpgradeSessions{
		info:   make(map[uuid.UUID][]fleetsvc.SessionUpgradeInfo),
		refuse: make(map[uuid.UUID]bool),
		ensure: func(serverID, instanceID uuid.UUID) {
			if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?) ON CONFLICT (id) DO NOTHING`, instanceID, serverID); err != nil {
				t.Fatalf("建实例行: %v", err)
			}
		},
	}
	e.svc.UseSessions(f)
	return f
}

func (f *fakeUpgradeSessions) Tombstone(serverID uuid.UUID, reason string)                     {}
func (f *fakeUpgradeSessions) TombstoneInstance(serverID, instanceID uuid.UUID, reason string) {}

func (f *fakeUpgradeSessions) UpgradeSessions(serverID uuid.UUID) []fleetsvc.SessionUpgradeInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fleetsvc.SessionUpgradeInfo(nil), f.info[serverID]...)
}

func (f *fakeUpgradeSessions) Transports(uuid.UUID) map[uuid.UUID]string { return nil }
func (f *fakeUpgradeSessions) TransportFacts(uuid.UUID) map[uuid.UUID]SessionTransportFacts {
	return nil
}

func (f *fakeUpgradeSessions) RenegotiateAccess(bool) {}
func (f *fakeUpgradeSessions) ConfigChanged()         {}

func (f *fakeUpgradeSessions) SendUpgrade(serverID, instanceID uuid.UUID, cmd fleetsvc.UpgradeCommand) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse[instanceID] {
		return false
	}
	online := false
	for _, si := range f.info[serverID] {
		online = online || si.InstanceID == instanceID
	}
	if !online {
		return false
	}
	f.sent = append(f.sent, sentUpgrade{serverID, instanceID, cmd})
	return true
}

// setOnline 让这台服务器只有主机器连着（实例 id = 服务器 id）。
func (f *fakeUpgradeSessions) setOnline(serverID uuid.UUID, inf fleetsvc.SessionUpgradeInfo) {
	inf.InstanceID = serverID
	f.setMachines(serverID, inf)
}

// setMachines 设这台服务器连着的几台机器（InstanceID 必填）。
func (f *fakeUpgradeSessions) setMachines(serverID uuid.UUID, infos ...fleetsvc.SessionUpgradeInfo) {
	for _, inf := range infos {
		f.ensure(serverID, inf.InstanceID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.info[serverID] = infos
}

// setRefuse 让这台服务器主机器的会话排不上命令。
func (f *fakeUpgradeSessions) setRefuse(serverID uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuse[serverID] = true
}

func (f *fakeUpgradeSessions) commands() []sentUpgrade {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentUpgrade{}, f.sent...)
}

func upgradeOnlineInfo() fleetsvc.SessionUpgradeInfo {
	return fleetsvc.SessionUpgradeInfo{UpgradeV1: true, BuildSerial: 1, Arch: "amd64"}
}

// upgradeDist 写入双架构发布包并装配分发；返回 amd64 摘要。
func upgradeDist(t *testing.T, svc *fleetsvc.Service) string {
	t.Helper()
	dir := t.TempDir()
	amd64 := []byte("fake-amd64-" + t.Name())
	arm64 := []byte("fake-arm64-" + t.Name())
	sha := distSum(amd64)
	writeDist(t, dir, map[string][]byte{
		fleetsvc.PdndArtifactAMD64: amd64,
		fleetsvc.PdndArtifactARM64: arm64,
		fleetsvc.PdndManifestFile:  twoArchManifest(amd64, arm64),
		fleetsvc.PdndSignatureFile: validSig(),
	})
	svc.UsePdndDist(dir, "https://panel.example.test")
	return sha
}

func upgradeJobID(t *testing.T, e *invEnv, ctx context.Context, serverID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `SELECT id FROM server_instance_upgrades WHERE server_id = ? ORDER BY created_at DESC LIMIT 1`, serverID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func upgradeOpenCount(t *testing.T, e *invEnv, ctx context.Context, serverID uuid.UUID) int {
	t.Helper()
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM server_instance_upgrades WHERE server_id = ? AND status IN ('sent', 'staged')`, serverID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRequestUpgradesCreatesAndDispatches(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	amd64SHA := upgradeDist(t, e.fleet)

	a := e.readyServer(t, ctx, "upg-a")
	b := e.readyServer(t, ctx, "upg-b")
	c := e.readyServer(t, ctx, "upg-c")
	sess.setOnline(a.ID, upgradeOnlineInfo())
	sess.setOnline(b.ID, upgradeOnlineInfo())
	sess.setOnline(c.ID, upgradeOnlineInfo())
	sess.setRefuse(c.ID)

	missing := uuid.New()
	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{a.ID, b.ID, missing, a.ID, c.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.TargetVersion != "v2026.10.21" {
		t.Fatalf("TargetVersion=%q", batch.TargetVersion)
	}
	if len(batch.Results) != 4 {
		t.Fatalf("Results len=%d", len(batch.Results))
	}
	wantOrder := []uuid.UUID{a.ID, b.ID, missing, c.ID}
	for i, id := range wantOrder {
		if batch.Results[i].ServerID != id {
			t.Fatalf("[%d] server=%v", i, batch.Results[i].ServerID)
		}
	}
	if !batch.Results[0].OK || batch.Results[0].Reason != "" {
		t.Fatalf("A: %+v", batch.Results[0])
	}
	if !batch.Results[1].OK {
		t.Fatalf("B: %+v", batch.Results[1])
	}
	if batch.Results[2].OK || batch.Results[2].Reason != fleetsvc.UpgradeBlockNotFound {
		t.Fatalf("missing: %+v", batch.Results[2])
	}
	if batch.Results[3].OK || batch.Results[3].Reason != fleetsvc.UpgradeBlockNotConnected {
		t.Fatalf("C: %+v", batch.Results[3])
	}

	assertUpgradeSentRow(t, e, ctx, a.ID, amd64SHA)
	assertUpgradeSentRow(t, e, ctx, b.ID, amd64SHA)

	var cStatus, cReason sql.NullString
	var cFinished sql.NullTime
	if err := e.row(ctx, `SELECT status, reason_code, finished_at FROM server_instance_upgrades WHERE server_id = ?`, c.ID).
		Scan(&cStatus, &cReason, &cFinished); err != nil {
		t.Fatal(err)
	}
	if cStatus.String != fleetsvc.UpgradeFailed || cReason.String != fleetsvc.UpgradeBlockNotConnected || !cFinished.Valid {
		t.Fatalf("C 行: status=%s reason=%s finished=%v", cStatus.String, cReason.String, cFinished.Valid)
	}

	jobA := upgradeJobID(t, e, ctx, a.ID)
	cmds := sess.commands()
	var foundA bool
	for _, sc := range cmds {
		if sc.serverID != a.ID {
			continue
		}
		foundA = true
		if sc.cmd.JobID != jobA {
			t.Fatalf("JobID %v want %v", sc.cmd.JobID, jobA)
		}
		wantURL := "https://panel.example.test/pdnd/bin/" + fleetsvc.PdndArtifactAMD64
		if sc.cmd.BinaryURL != wantURL {
			t.Fatalf("BinaryURL=%q", sc.cmd.BinaryURL)
		}
		if sc.cmd.ConfirmWithinSec != fleetsvc.UpgradeConfirmWithinSec {
			t.Fatalf("ConfirmWithinSec=%d", sc.cmd.ConfirmWithinSec)
		}
		if len(sc.cmd.Manifest) == 0 || len(sc.cmd.Signature) == 0 {
			t.Fatal("Manifest/Signature 应非空")
		}
	}
	if !foundA {
		t.Fatal("未下发 A 的命令")
	}

	batch2, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{a.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch2.Results[0].OK || batch2.Results[0].Reason != fleetsvc.UpgradeBlockInProgress {
		t.Fatalf("二次 A: %+v", batch2.Results[0])
	}
	if upgradeOpenCount(t, e, ctx, a.ID) != 1 {
		t.Fatal("A 应仍只有一条未结束任务")
	}
}

func assertUpgradeSentRow(t *testing.T, e *invEnv, ctx context.Context, serverID uuid.UUID, sha string) {
	t.Helper()
	var status string
	var sentAt sql.NullTime
	var targetSHA string
	var createdAt, deadlineAt time.Time
	if err := e.row(ctx, `SELECT status, sent_at, target_sha256, created_at, deadline_at FROM server_instance_upgrades WHERE server_id = ? AND status = 'sent'`, serverID).
		Scan(&status, &sentAt, &targetSHA, &createdAt, &deadlineAt); err != nil {
		t.Fatal(err)
	}
	if !sentAt.Valid || targetSHA != sha || !deadlineAt.After(createdAt) {
		t.Fatalf("server %s: sent=%v sha=%s deadline order", serverID, sentAt.Valid, targetSHA)
	}
}

func TestRequestUpgradesPreconditions(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)

	_, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{uuid.New()}, nil)
	_ = invWantCode(t, err, errs.Unavailable)

	upgradeDist(t, e.fleet)

	a := e.readyServer(t, ctx, "pre-a")
	b := e.readyServer(t, ctx, "pre-b")
	sess.setOnline(b.ID, fleetsvc.SessionUpgradeInfo{UpgradeV1: false, BuildSerial: 1, Arch: "amd64"})

	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{a.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Results[0].OK || batch.Results[0].Reason != fleetsvc.UpgradeBlockNotConnected {
		t.Fatalf("A 不在线: %+v", batch.Results[0])
	}
	var nA int
	if err := e.row(ctx, `SELECT count(*) FROM server_instance_upgrades WHERE server_id = ?`, a.ID).Scan(&nA); err != nil {
		t.Fatal(err)
	}
	if nA != 0 {
		t.Fatal("A 不应有升级行")
	}

	batch, err = e.fleet.RequestUpgrades(ctx, []uuid.UUID{b.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Results[0].OK || batch.Results[0].Reason != fleetsvc.UpgradeBlockNoSupport {
		t.Fatalf("B: %+v", batch.Results[0])
	}

	_, err = e.fleet.RequestUpgrades(ctx, nil, nil)
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["server_ids"] == "" {
		t.Fatal("应有 server_ids 字段")
	}

	many := make([]uuid.UUID, 51)
	for i := range many {
		many[i] = uuid.New()
	}
	_, err = e.fleet.RequestUpgrades(ctx, many, nil)
	_ = invWantCode(t, err, errs.ValidationFailed)

	dir := t.TempDir()
	amd64 := []byte("manifest-only")
	writeDist(t, dir, map[string][]byte{
		fleetsvc.PdndManifestFile:  twoArchManifest(amd64, []byte("arm")),
		fleetsvc.PdndArtifactAMD64: amd64,
	})
	e.fleet.UsePdndDist(dir, "https://panel.example.test")
	_, err = e.fleet.RequestUpgrades(ctx, []uuid.UUID{b.ID}, nil)
	if err == nil {
		t.Fatal("缺签名应失败")
	}
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.Conflict {
		t.Fatalf("want conflict: %v", err)
	}
	if !strings.HasPrefix(ee.Message, "现在不能在线升级：") {
		t.Fatalf("消息: %s", ee.Message)
	}
}

func requestOneUpgrade(t *testing.T, e *invEnv, ctx context.Context, sess *fakeUpgradeSessions, serverID uuid.UUID) {
	t.Helper()
	sess.setOnline(serverID, upgradeOnlineInfo())
	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{serverID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Results[0].OK {
		t.Fatalf("发起失败: %+v", batch.Results[0])
	}
}

func TestRecordUpgradeReportTransitions(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)

	a := e.readyServer(t, ctx, "rpt-a")
	b := e.readyServer(t, ctx, "rpt-b")
	upgradeDist(t, e.fleet)
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	requestOneUpgrade(t, e, ctx, sess, b.ID)

	jobA := upgradeJobID(t, e, ctx, a.ID)
	jobB := upgradeJobID(t, e, ctx, b.ID)

	var targetSHA string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE id = ?`, jobA).Scan(&targetSHA); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{JobID: jobA, Phase: fleetsvc.UpgradePhaseStaged}, now); err != nil {
		t.Fatal(err)
	}
	var st string
	var stagedAt sql.NullTime
	if err := e.row(ctx, `SELECT status, staged_at FROM server_instance_upgrades WHERE id = ?`, jobA).Scan(&st, &stagedAt); err != nil {
		t.Fatal(err)
	}
	if st != fleetsvc.UpgradeStaged || !stagedAt.Valid {
		t.Fatalf("staged: %s %v", st, stagedAt.Valid)
	}

	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{JobID: jobA, Phase: fleetsvc.UpgradePhaseStaged}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE id = ?`, jobA).Scan(&st); err != nil || st != fleetsvc.UpgradeStaged {
		t.Fatalf("重复 staged: %s err=%v", st, err)
	}

	if err := e.svc.RecordHello(ctx, a.ID, Hello{BinarySHA256: targetSHA}, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE id = ?`, jobA).Scan(&st); err != nil || st != fleetsvc.UpgradeSucceeded {
		t.Fatalf("hello 对账 succeeded: %s", st)
	}

	// Hello 已把 A 的摘要写成目标；改回旧摘要才能再发起一次（否则是 up_to_date）
	if err := e.exec(ctx, `UPDATE servers SET binary_sha256 = ? WHERE id = ?`, strings.Repeat("d", 64), a.ID); err != nil {
		t.Fatal(err)
	}
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	jobA2 := upgradeJobID(t, e, ctx, a.ID)
	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{
		JobID: jobA2, Phase: fleetsvc.UpgradePhaseStaged,
	}, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{
		JobID: jobA2, Phase: fleetsvc.UpgradePhaseRolledBack, ReasonCode: "confirm_timeout",
	}, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	var reason sql.NullString
	if err := e.row(ctx, `SELECT status, reason_code FROM server_instance_upgrades WHERE id = ?`, jobA2).Scan(&st, &reason); err != nil {
		t.Fatal(err)
	}
	if st != fleetsvc.UpgradeRolledBack || reason.String != "confirm_timeout" {
		t.Fatalf("rolled_back: %s %s", st, reason.String)
	}

	// 已判 succeeded 之后，助手回退失败报 FAILED rollback_failed：以节点回报为准，要人工处理
	if err := e.exec(ctx, `UPDATE servers SET binary_sha256 = ? WHERE id = ?`, strings.Repeat("d", 64), a.ID); err != nil {
		t.Fatal(err)
	}
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	jobA3 := upgradeJobID(t, e, ctx, a.ID)
	if err := e.svc.RecordHello(ctx, a.ID, Hello{BinarySHA256: targetSHA}, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{
		JobID: jobA3, Phase: fleetsvc.UpgradePhaseFailed, ReasonCode: "rollback_failed",
	}, now.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT status, reason_code FROM server_instance_upgrades WHERE id = ?`, jobA3).Scan(&st, &reason); err != nil {
		t.Fatal(err)
	}
	if st != fleetsvc.UpgradeFailed || reason.String != "rollback_failed" {
		t.Fatalf("succeeded 之后的 rollback_failed: %s %s", st, reason.String)
	}

	detail := strings.Repeat("x", 2000)
	if err := e.svc.RecordUpgradeReport(ctx, b.ID, fleetsvc.UpgradeReport{
		JobID: jobB, Phase: fleetsvc.UpgradePhaseFailed, ReasonCode: "", Detail: detail,
	}, now); err != nil {
		t.Fatal(err)
	}
	var detailLen int
	if err := e.row(ctx, `SELECT status, reason_code, octet_length(detail) FROM server_instance_upgrades WHERE id = ?`, jobB).
		Scan(&st, &reason, &detailLen); err != nil {
		t.Fatal(err)
	}
	if st != fleetsvc.UpgradeFailed || reason.String != "unknown" || detailLen > 1024 {
		t.Fatalf("failed B: %s %s len=%d", st, reason.String, detailLen)
	}

	beforeA, beforeB := jobA3, jobB
	_ = e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{JobID: uuid.Nil, Phase: fleetsvc.UpgradePhaseFailed}, now)
	_ = e.svc.RecordUpgradeReport(ctx, b.ID, fleetsvc.UpgradeReport{JobID: jobA3, Phase: fleetsvc.UpgradePhaseFailed}, now)
	if upgradeJobID(t, e, ctx, a.ID) != beforeA {
		t.Fatal("Nil JobID 不应改行")
	}
	if upgradeJobID(t, e, ctx, b.ID) != beforeB {
		t.Fatal("错 server 的 JobID 不应改 B")
	}
}

func TestWatchUpgradesTimesOut(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)

	a := e.readyServer(t, ctx, "watch-a")
	upgradeDist(t, e.fleet)
	requestOneUpgrade(t, e, ctx, sess, a.ID)

	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET created_at = now() - interval '1 hour', deadline_at = now() - interval '1 minute' WHERE server_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}

	n, err := e.svc.WatchUpgrades(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("WatchUpgrades=%d", n)
	}
	var st string
	var finished sql.NullTime
	if err := e.row(ctx, `SELECT status, finished_at FROM server_instance_upgrades WHERE server_id = ?`, a.ID).Scan(&st, &finished); err != nil {
		t.Fatal(err)
	}
	if st != fleetsvc.UpgradeTimedOut || !finished.Valid {
		t.Fatalf("timeout: %s finished=%v", st, finished.Valid)
	}

	if err := e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{
		JobID: upgradeJobID(t, e, ctx, a.ID), Phase: fleetsvc.UpgradePhaseRolledBack, ReasonCode: "confirm_timeout",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE server_id = ?`, a.ID).Scan(&st); err != nil || st != fleetsvc.UpgradeRolledBack {
		t.Fatalf("超时后 rolled_back: %s", st)
	}
}

// 面板先判了超时，新版随后才连上：这台最近一次任务改判 succeeded；更早的超时不翻
func TestUpgradeSucceedsAfterTimeoutOnlyLatest(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)

	a := e.readyServer(t, ctx, "late-a")
	upgradeDist(t, e.fleet)
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	first := upgradeJobID(t, e, ctx, a.ID)
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET created_at = now() - interval '2 hour', deadline_at = now() - interval '1 hour' WHERE id = ?`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.WatchUpgrades(ctx); err != nil {
		t.Fatal(err)
	}
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	second := upgradeJobID(t, e, ctx, a.ID)
	if second == first {
		t.Fatal("应建了第二条任务")
	}
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET created_at = now() - interval '1 hour', deadline_at = now() - interval '1 minute' WHERE id = ?`, second); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.WatchUpgrades(ctx); err != nil {
		t.Fatal(err)
	}

	var targetSHA string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE id = ?`, second).Scan(&targetSHA); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordHello(ctx, a.ID, Hello{BinarySHA256: targetSHA}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var st1, st2 string
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE id = ?`, first).Scan(&st1); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE id = ?`, second).Scan(&st2); err != nil {
		t.Fatal(err)
	}
	if st1 != fleetsvc.UpgradeTimedOut || st2 != fleetsvc.UpgradeSucceeded {
		t.Fatalf("更早的应仍超时、最近的应改判成功：%s %s", st1, st2)
	}
}

func TestServerUpgradeViewsInList(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	a := e.readyServer(t, ctx, "list-a")
	b := e.readyServer(t, ctx, "list-b")
	c := e.readyServer(t, ctx, "list-c")

	sess.setOnline(a.ID, upgradeOnlineInfo())
	requestOneUpgrade(t, e, ctx, sess, a.ID)
	jobA := upgradeJobID(t, e, ctx, a.ID)
	now := time.Now()
	_ = e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{JobID: jobA, Phase: fleetsvc.UpgradePhaseStaged}, now)
	_ = e.svc.RecordUpgradeReport(ctx, a.ID, fleetsvc.UpgradeReport{
		JobID: jobA, Phase: fleetsvc.UpgradePhaseRolledBack, ReasonCode: "confirm_timeout",
	}, now)

	sess.setOnline(b.ID, upgradeOnlineInfo())

	list, err := e.svc.ListServers(ctx, ServerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var srvA, srvB, srvC *Server
	for i := range list {
		switch list[i].ID {
		case a.ID:
			srvA = &list[i]
		case b.ID:
			srvB = &list[i]
		case c.ID:
			srvC = &list[i]
		}
	}
	if srvA == nil || srvB == nil || srvC == nil {
		t.Fatal("列表缺服务器")
	}
	if srvA.LastUpgrade == nil || srvA.LastUpgrade.Status != fleetsvc.UpgradeRolledBack {
		t.Fatalf("A LastUpgrade: %+v", srvA.LastUpgrade)
	}
	if !srvA.Upgrade.Available {
		t.Fatalf("A 应可升: %+v", srvA.Upgrade)
	}
	if srvB.LastUpgrade != nil {
		t.Fatalf("B LastUpgrade 应为 nil: %+v", srvB.LastUpgrade)
	}
	if srvB.Upgrade.TargetVersion != "v2026.10.21" || !srvB.Upgrade.Available {
		t.Fatalf("B Upgrade: %+v", srvB.Upgrade)
	}
	if srvC.Upgrade.Reason != fleetsvc.UpgradeBlockNotConnected {
		t.Fatalf("C: %+v", srvC.Upgrade)
	}
}

func TestServerUpgradesConstraints(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.readyServer(t, ctx, "cnst-srv")
	sha := strings.Repeat("c", 64)
	ver := "v2026.10.21"

	if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, srv.ID, srv.ID); err != nil {
		t.Fatal(err)
	}
	insertOpen := func() error {
		return e.exec(ctx, `INSERT INTO server_instance_upgrades
			(server_id, instance_id, target_version, target_serial, target_sha256, status, created_at, deadline_at)
			VALUES (?, ?, ?, 1, ?, 'sent', now(), now() + interval '1 hour')`, srv.ID, srv.ID, ver, sha)
	}
	if err := insertOpen(); err != nil {
		t.Fatal(err)
	}
	err := e.invSavepoint(t, ctx, insertOpen)
	if err == nil {
		t.Fatal("第二条未结束任务应违反唯一索引")
	}
	if testkit.SQLState(err) != "23505" {
		t.Fatalf("唯一索引: state=%q err=%v", testkit.SQLState(err), err)
	}

	err = e.invSavepoint(t, ctx, func() error {
		return e.exec(ctx, `INSERT INTO server_instance_upgrades
			(server_id, instance_id, target_version, target_serial, target_sha256, status, finished_at, created_at, deadline_at)
			VALUES (?, ?, ?, 1, ?, 'failed', now(), now(), now() + interval '1 hour')`, srv.ID, srv.ID, ver, sha)
	})
	if err == nil {
		t.Fatal("failed 无 reason_code 应失败")
	}
	if testkit.SQLState(err) != "23514" {
		t.Fatalf("reason_shape: %q %v", testkit.SQLState(err), err)
	}

	err = e.invSavepoint(t, ctx, func() error {
		return e.exec(ctx, `INSERT INTO server_instance_upgrades
			(server_id, instance_id, target_version, target_serial, target_sha256, status, finished_at, created_at, deadline_at)
			VALUES (?, ?, ?, 1, ?, 'succeeded', now(), now(), now())`, srv.ID, srv.ID, ver, sha)
	})
	if err == nil {
		t.Fatal("deadline_at <= created_at 应失败")
	}
	if testkit.SQLState(err) != "23514" {
		t.Fatalf("deadline_order: %q %v", testkit.SQLState(err), err)
	}
}

// 没就绪的服务器经 node 实现的 Servers 端口报给 fleet，判成 not_ready（在线、协商了升级也不行）。
func TestRequestUpgradesNotReadyViaPort(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	s := e.server(t, ctx, "nr-a")
	if s.Status == ServerReady {
		t.Fatalf("夹具应建未就绪的服务器，得到 %s", s.Status)
	}
	sess.setOnline(s.ID, upgradeOnlineInfo())
	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{s.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Results[0].OK || batch.Results[0].Reason != fleetsvc.UpgradeBlockNotReady {
		t.Fatalf("未就绪: %+v", batch.Results[0])
	}
	if n := upgradeOpenCount(t, e, ctx, s.ID); n != 0 {
		t.Fatalf("未就绪不该建任务，未结束任务 %d 条", n)
	}
}

// 多机服务器（12-10 生产上两台多机服务器的加进来的机器一直停在旧版）：一次发起给每台能升的机器各建一条任务、各发到自己的会话；
// 回报与 Hello 只对账发出它的那台机器的任务；服务器的「最近一次升级」要等几台都成功才算成功，机器列表里各台各显示自己的
func TestRequestUpgradesCoversEveryMachine(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	srv := e.readyServer(t, ctx, "multi")
	extra1, extra2 := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	old := strings.Repeat("b", 64)
	machine := func(id uuid.UUID) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID = id
		inf.BinarySHA256 = &old
		return inf
	}
	sess.setMachines(srv.ID, machine(srv.ID), machine(extra1), machine(extra2))
	sess.setRefuse(extra2) // 这台的会话排不上命令：记 failed，另外两台照升

	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Results[0].OK {
		t.Fatalf("有机器排上了就算发起成功: %+v", batch.Results[0])
	}
	jobOf := func(inst uuid.UUID) (id uuid.UUID, status string) {
		t.Helper()
		if err := e.row(ctx, `SELECT id, status FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC LIMIT 1`, inst).Scan(&id, &status); err != nil {
			t.Fatalf("机器 %s 没有任务: %v", inst, err)
		}
		return id, status
	}
	jobMain, stMain := jobOf(srv.ID)
	jobX1, stX1 := jobOf(extra1)
	_, stX2 := jobOf(extra2)
	if stMain != fleetsvc.UpgradeSent || stX1 != fleetsvc.UpgradeSent || stX2 != fleetsvc.UpgradeFailed {
		t.Fatalf("各台任务: main=%s extra1=%s extra2=%s", stMain, stX1, stX2)
	}
	sentTo := map[uuid.UUID]uuid.UUID{}
	for _, c := range sess.commands() {
		sentTo[c.instanceID] = c.cmd.JobID
	}
	if len(sentTo) != 2 || sentTo[srv.ID] != jobMain || sentTo[extra1] != jobX1 {
		t.Fatalf("命令应发到各自机器、带各自的任务: %+v", sentTo)
	}

	// 再发起一次：两台有没结束的任务不重发，extra2 上次失败了，这次补上（这回排得上）
	sess.mu.Lock()
	delete(sess.refuse, extra2)
	sess.mu.Unlock()
	if _, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := e.row(ctx, `SELECT count(*) FROM server_instance_upgrades WHERE server_id = ? AND status IN ('sent', 'staged')`, srv.ID).Scan(&open); err != nil || open != 3 {
		t.Fatalf("三台各一条没结束的任务，得 %d（%v）", open, err)
	}
	jobX2, _ := jobOf(extra2)

	// extra1 的回报带着主机器的任务 id：不动主机器的任务
	inX1 := withInstance(ctx, extra1)
	if err := e.svc.RecordUpgradeReport(inX1, srv.ID, fleetsvc.UpgradeReport{JobID: jobMain, Phase: fleetsvc.UpgradePhaseFailed, ReasonCode: "apply_failed"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, st := jobOf(srv.ID); st != fleetsvc.UpgradeSent {
		t.Fatalf("别的机器的回报不该改主机器的任务: %s", st)
	}

	// extra1 以新版连上：只有它的任务成功；服务器仍在升级
	var target string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE id = ?`, jobX1).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordHello(inX1, srv.ID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, st := jobOf(extra1); st != fleetsvc.UpgradeSucceeded {
		t.Fatalf("extra1 应成功: %s", st)
	}
	if _, st := jobOf(srv.ID); st != fleetsvc.UpgradeSent {
		t.Fatalf("extra1 的 Hello 不该判主机器成功: %s", st)
	}
	got, err := e.svc.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastUpgrade == nil || (got.LastUpgrade.Status != fleetsvc.UpgradeSent && got.LastUpgrade.Status != fleetsvc.UpgradeStaged) {
		t.Fatalf("还有机器在升，服务器应显示升级中: %+v", got.LastUpgrade)
	}
	if got.AgentVersion != nil && *got.AgentVersion == "v-new" {
		t.Fatal("加进来的机器的版本不该写到服务器行上")
	}

	// 主机器与 extra2 也连上：服务器显示成功；机器列表各台显示自己的任务与版本
	for _, inst := range []uuid.UUID{srv.ID, extra2} {
		if err := e.svc.RecordHello(withInstance(ctx, inst), srv.ID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, st := jobOf(extra2); st != fleetsvc.UpgradeSucceeded {
		t.Fatalf("extra2 应成功（任务 %s）: %s", jobX2, st)
	}
	got, err = e.svc.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastUpgrade == nil || got.LastUpgrade.Status != fleetsvc.UpgradeSucceeded {
		t.Fatalf("几台都成功后服务器应显示成功: %+v", got.LastUpgrade)
	}
	views, err := e.svc.ServerInstances(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, v := range views {
		if v.LastUpgrade == nil || v.LastUpgrade.Status != fleetsvc.UpgradeSucceeded || v.Version != "v-new" {
			t.Fatalf("机器 %s: version=%q upgrade=%+v", v.ID, v.Version, v.LastUpgrade)
		}
		seen++
	}
	if seen != 3 {
		t.Fatalf("机器列表应有 3 台，得 %d", seen)
	}
}

// 按机器升级：只给选中的那台建任务、发命令，同一服务器下别的旧版机器不动；机器列表逐台给出能不能升
func TestRequestUpgradesMachineFilter(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	srv := e.readyServer(t, ctx, "pick")
	extra1, extra2 := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	old := strings.Repeat("b", 64)
	machine := func(id uuid.UUID) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID = id
		inf.BinarySHA256 = &old
		return inf
	}
	sess.setMachines(srv.ID, machine(srv.ID), machine(extra1), machine(extra2))

	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, []uuid.UUID{extra1})
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Results[0].OK {
		t.Fatalf("选中的机器排上了就算成功: %+v", batch.Results[0])
	}
	var all, mine int
	if err := e.row(ctx, `SELECT count(*), count(*) FILTER (WHERE instance_id = ? AND status = 'sent') FROM server_instance_upgrades WHERE server_id = ?`,
		extra1, srv.ID).Scan(&all, &mine); err != nil {
		t.Fatal(err)
	}
	if all != 1 || mine != 1 {
		t.Fatalf("只该给 extra1 建一条任务：共 %d 条，extra1 的 %d 条", all, mine)
	}
	cmds := sess.commands()
	if len(cmds) != 1 || cmds[0].instanceID != extra1 {
		t.Fatalf("命令只该发给 extra1: %+v", cmds)
	}

	// 机器列表：extra1 正在升级，主机器与 extra2 还能升
	views, err := e.svc.ServerInstances(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]string{srv.ID: "", extra1: fleetsvc.UpgradeBlockInProgress, extra2: ""}
	for _, v := range views {
		w, ok := want[v.ID]
		if !ok {
			continue
		}
		if v.Upgrade.Reason != w || v.Upgrade.Available != (w == "") || v.Upgrade.TargetVersion == "" {
			t.Fatalf("机器 %s 的能否升级: %+v，期望原因 %q", v.ID, v.Upgrade, w)
		}
		delete(want, v.ID)
	}
	if len(want) != 0 {
		t.Fatalf("机器列表缺了: %v", want)
	}

	// 选的机器不在这台服务器下（或没连着）：这台服务器按没在线会话回，不升任何机器
	batch, err = e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, []uuid.UUID{uuid.Must(uuid.NewV7())})
	if err != nil {
		t.Fatal(err)
	}
	if batch.Results[0].OK || batch.Results[0].Reason != fleetsvc.UpgradeBlockNotConnected {
		t.Fatalf("选的机器不在应 not_connected: %+v", batch.Results[0])
	}
	if n := len(sess.commands()); n != 1 {
		t.Fatalf("不该再发命令，共 %d 条", n)
	}
}
