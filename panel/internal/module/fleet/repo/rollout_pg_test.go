package repo

// 节点端收敛的设置与两条任务查询（rollout.go）的 PostgreSQL 集成测试。

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

type rolloutRepoEnv struct {
	t    *testing.T
	ctx  context.Context
	repo *Repo
	exec func(q string, args ...any)
}

func newRolloutRepoEnv(t *testing.T) *rolloutRepoEnv {
	t.Helper()
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	return &rolloutRepoEnv{t: t, ctx: ctx, repo: New(d), exec: func(q string, args ...any) {
		t.Helper()
		if err := d.Conn(ctx).Exec(q, args...).Error; err != nil {
			t.Fatal(err)
		}
	}}
}

// machine 建一台服务器和它的主机器（实例 id = 服务器 id），返回这个 id。
func (e *rolloutRepoEnv) machine(name string) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO servers (id, name, status) VALUES (?, ?, 'ready')`, id, name)
	e.exec(`INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, id, id)
	return id
}

// job 给这台机器插一条已结束的任务（finished 为 nil 时是在途的 sent）。
func (e *rolloutRepoEnv) job(instance uuid.UUID, kind string, serial int64, status string, reason *string, created time.Time, finished *time.Time) {
	e.t.Helper()
	e.exec(`INSERT INTO server_instance_upgrades
		(server_id, instance_id, kind, target_version, target_serial, target_sha256, status, reason_code, created_at, finished_at, deadline_at)
		VALUES (?, ?, ?, 'v-test', ?, repeat('a', 64), ?, ?, ?, ?, ?)`,
		instance, instance, kind, serial, status, reason, created, finished, created.Add(time.Hour))
}

func TestRolloutRowPG(t *testing.T) {
	e := newRolloutRepoEnv(t)
	row, err := e.repo.LoadRollout(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if row.Mode != "observe" || !row.Follow || row.TargetManifestSHA != nil || row.TargetVersion != nil ||
		row.TargetSerial != nil || row.TargetSince != nil || row.Pilots == nil || len(row.Pilots) != 0 {
		t.Fatalf("迁移种下的行不对：%+v", row)
	}

	// 只改给出的字段，同时写 updated_at
	at := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	mode, follow := "off", false
	if err := e.repo.UpdateRollout(e.ctx, RolloutPatch{Mode: &mode}, at); err != nil {
		t.Fatal(err)
	}
	if row, err = e.repo.LoadRollout(e.ctx, true); err != nil || row.Mode != "off" || !row.Follow || !row.UpdatedAt.Equal(at) {
		t.Fatalf("只改 mode：%+v %v", row, err)
	}
	a, b := e.machine("ro-repo-a"), e.machine("ro-repo-b")
	pilots := []uuid.UUID{b, a}
	since := at.Add(time.Minute)
	sha := strings.Repeat("c", 64)
	if err := e.repo.UpdateRollout(e.ctx, RolloutPatch{
		Follow: &follow, Pilots: &pilots, Target: &RolloutTarget{ManifestSHA: sha, Version: "v9", Serial: 9, Since: since},
	}, since); err != nil {
		t.Fatal(err)
	}
	row, err = e.repo.LoadRollout(e.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if row.Mode != "off" || row.Follow || len(row.Pilots) != 2 || row.Pilots[0] != b || row.Pilots[1] != a ||
		row.TargetManifestSHA == nil || *row.TargetManifestSHA != sha || *row.TargetVersion != "v9" || *row.TargetSerial != 9 ||
		!row.TargetSince.Equal(since) || !row.UpdatedAt.Equal(since) {
		t.Fatalf("改跟随、试点与目标：%+v", row)
	}
	// 清空目标与试点：别的不动
	empty := []uuid.UUID{}
	if err := e.repo.UpdateRollout(e.ctx, RolloutPatch{Pilots: &empty, Target: &RolloutTarget{}}, since); err != nil {
		t.Fatal(err)
	}
	if row, err = e.repo.LoadRollout(e.ctx, false); err != nil || row.TargetManifestSHA != nil || row.TargetSince != nil ||
		len(row.Pilots) != 0 || row.Mode != "off" || row.Follow {
		t.Fatalf("清空目标与试点：%+v %v", row, err)
	}
}

func TestRolloutExcludedPG(t *testing.T) {
	e := newRolloutRepoEnv(t)
	a, b := e.machine("ro-excl-a"), e.machine("ro-excl-b")
	at := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id     uuid.UUID
		reason string
		at     time.Time
	}{{b, "线路在修", at}, {a, "客户要求", at.Add(time.Minute)}, {b, "线路还在修", at.Add(time.Hour)}} {
		if err := e.repo.UpsertRolloutExcluded(e.ctx, c.id, c.reason, c.at); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := e.repo.ListRolloutExcluded(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 已在名单里的只更新原因，加入时刻不变（所以 b 仍排在前）
	if len(rows) != 2 || rows[0].ServerID != b || rows[0].Reason != "线路还在修" || !rows[0].CreatedAt.Equal(at) ||
		rows[1].ServerID != a || rows[1].Reason != "客户要求" {
		t.Fatalf("名单不对：%+v", rows)
	}
	if removed, err := e.repo.DeleteRolloutExcluded(e.ctx, b); err != nil || !removed {
		t.Fatalf("移出：%v %v", removed, err)
	}
	if removed, err := e.repo.DeleteRolloutExcluded(e.ctx, b); err != nil || removed {
		t.Fatalf("本来不在名单里应返回 false：%v %v", removed, err)
	}
	// 服务器删了，名单行跟着没（ON DELETE CASCADE）；机器行对服务器是 RESTRICT，先删它
	e.exec(`DELETE FROM server_instances WHERE server_id = ?`, a)
	e.exec(`DELETE FROM servers WHERE id = ?`, a)
	if rows, err = e.repo.ListRolloutExcluded(e.ctx); err != nil || len(rows) != 0 {
		t.Fatalf("服务器删掉后名单应为空：%+v %v", rows, err)
	}
}

func TestRolloutJobQueriesPG(t *testing.T) {
	e := newRolloutRepoEnv(t)
	a, b, c := e.machine("ro-job-a"), e.machine("ro-job-b"), e.machine("ro-job-c")
	since := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return since.Add(time.Duration(min) * time.Minute) }
	done := func(min int) *time.Time { v := at(min); return &v }
	why := func(s string) *string { return &s }

	// a：目标定下之前的一条（不算）、之后失败两次再成功一次、再从这个目标退回一次，另有一条别的序号的（不算）
	e.job(a, "upgrade", 9, "failed", why("verify_failed"), at(-10), done(-9))
	e.job(a, "upgrade", 9, "failed", why("download_failed"), at(0), done(1))
	e.job(a, "upgrade", 9, "timed_out", nil, at(20), done(40))
	e.job(a, "upgrade", 9, "succeeded", nil, at(60), done(62))
	e.job(a, "upgrade", 8, "succeeded", nil, at(5), done(6))
	e.job(a, "revert", 9, "succeeded", nil, at(70), done(71))
	// b：一条在途的
	e.job(b, "upgrade", 9, "sent", nil, at(30), nil)
	// c：只有对别的目标的成功升级

	e.job(c, "upgrade", 7, "succeeded", nil, at(-600), done(-590))
	e.job(c, "upgrade", 7, "succeeded", nil, at(-300), done(-290))

	jobs, err := e.repo.RolloutJobs(e.ctx, 9, since)
	if err != nil {
		t.Fatal(err)
	}
	ja := jobs[a]
	if len(ja) != 4 || ja[0].Kind != "revert" || ja[0].Status != "succeeded" || ja[1].Kind != "upgrade" || ja[1].Status != "succeeded" ||
		ja[2].Status != "timed_out" || ja[3].Status != "failed" || ja[3].Kind != "upgrade" ||
		ja[3].ReasonCode == nil || *ja[3].ReasonCode != "download_failed" || ja[1].FinishedAt == nil || !ja[1].FinishedAt.Equal(at(62)) ||
		ja[0].InstanceID != a {
		t.Fatalf("a 对这个目标的任务应是 4 条（3 条升级、1 条退回）、新的在前（建于 since 那一刻的也算）：%+v", ja)
	}
	if jb := jobs[b]; len(jb) != 1 || jb[0].Status != "sent" || jb[0].FinishedAt != nil {
		t.Fatalf("b 的在途任务：%+v", jb)
	}
	if _, ok := jobs[c]; ok {
		t.Fatalf("c 对这个目标没有任务：%+v", jobs[c])
	}

	last, err := e.repo.LastSucceededUpgrades(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 不论目标、只看升级：a 是序号 9 那次（退回任务完成得更晚也不算），c 取较晚的一次，b 没有成功过
	if got, ok := last[a]; !ok || !got.Equal(at(62)) {
		t.Fatalf("a 最近一次成功升级应是 %s：%v", at(62), got)
	}
	if got, ok := last[c]; !ok || !got.Equal(at(-290)) {
		t.Fatalf("c 最近一次成功升级应是 %s：%v", at(-290), got)
	}
	if _, ok := last[b]; ok {
		t.Fatal("b 没有成功的升级")
	}
}
