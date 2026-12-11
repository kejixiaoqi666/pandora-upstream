package service

// 在线升级纯函数单测（不连库）。

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/model"
)

func upgradeTestTarget() PdndTarget {
	sha := strings.Repeat("a", 64)
	return PdndTarget{
		Available: true,
		Version:   "v2026.10.21",
		Serial:    100,
		Artifacts: map[string]PdndTargetArtifact{
			"linux-amd64": {
				File:      PdndArtifactAMD64,
				SHA256:    sha,
				Available: true,
			},
		},
	}
}

func upgradeTestFacts() upgradeFacts {
	b := strings.Repeat("b", 64)
	return upgradeFacts{
		Ready:  true,
		Online: true,
		Session: SessionUpgradeInfo{
			UpgradeV1:    true,
			BuildSerial:  1,
			Arch:         "amd64",
			BinarySHA256: &b,
		},
	}
}

func TestUpgradeBlockOrder(t *testing.T) {
	target := upgradeTestTarget()
	facts := upgradeTestFacts()
	art, reason := upgradeBlock(target, facts)
	if reason != "" || art.File != PdndArtifactAMD64 {
		t.Fatalf("基准: art=%+v reason=%q", art, reason)
	}

	shaA := strings.Repeat("a", 64)

	cases := []struct {
		name   string
		target *PdndTarget
		facts  upgradeFacts
		want   string
	}{
		{
			name:  "OpenJob",
			facts: func() upgradeFacts { f := upgradeTestFacts(); f.OpenJob = true; return f }(),
			want:  UpgradeBlockInProgress,
		},
		{
			name: "manifest_missing",
			target: &PdndTarget{
				Available: false,
				Reason:    UpgradeBlockManifestMissing,
				Serial:    100,
				Artifacts: target.Artifacts,
			},
			facts: upgradeTestFacts(),
			want:  UpgradeBlockManifestMissing,
		},
		{
			name:  "not_ready",
			facts: func() upgradeFacts { f := upgradeTestFacts(); f.Ready = false; return f }(),
			want:  UpgradeBlockNotReady,
		},
		{
			name:  "not_connected",
			facts: func() upgradeFacts { f := upgradeTestFacts(); f.Online = false; return f }(),
			want:  UpgradeBlockNotConnected,
		},
		{
			name: "no_upgrade_support",
			facts: func() upgradeFacts {
				f := upgradeTestFacts()
				f.Session.UpgradeV1 = false
				return f
			}(),
			want: UpgradeBlockNoSupport,
		},
		{
			name: "arch_unsupported",
			facts: func() upgradeFacts {
				f := upgradeTestFacts()
				f.Session.Arch = "riscv64"
				return f
			}(),
			want: UpgradeBlockArchUnsupported,
		},
		{
			name: "binary_mismatch",
			target: func() *PdndTarget {
				t := upgradeTestTarget()
				a := t.Artifacts["linux-amd64"]
				a.Available = false
				a.Reason = ""
				t.Artifacts["linux-amd64"] = a
				return &t
			}(),
			facts: upgradeTestFacts(),
			want:  UpgradeBlockBinaryMismatch,
		},
		{
			name: "up_to_date",
			facts: func() upgradeFacts {
				f := upgradeTestFacts()
				f.Session.BinarySHA256 = &shaA
				return f
			}(),
			want: UpgradeBlockUpToDate,
		},
		{
			name: "serial_not_newer",
			facts: func() upgradeFacts {
				f := upgradeTestFacts()
				f.Session.BuildSerial = 100
				return f
			}(),
			want: UpgradeBlockSerialNotNewer,
		},
		{
			name: "arch_AMD64_仍可升",
			facts: func() upgradeFacts {
				f := upgradeTestFacts()
				f.Session.Arch = "AMD64"
				return f
			}(),
			want: "",
		},
	}

	for _, tc := range cases {
		tgt := target
		if tc.target != nil {
			tgt = *tc.target
		}
		art, got := upgradeBlock(tgt, tc.facts)
		if got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
		if tc.want == "" && art.File != PdndArtifactAMD64 {
			t.Fatalf("%s: 应返回产物 %+v", tc.name, art)
		}
	}
}

func TestUpgradeJobViewUpdatedAt(t *testing.T) {
	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	sent := base.Add(time.Hour)
	staged := base.Add(2 * time.Hour)
	finished := base.Add(3 * time.Hour)
	reason := "confirm_timeout"

	m := model.ServerUpgrade{
		ID:            uuid.MustParse("018e0000-0000-7000-8000-000000000001"),
		Status:        UpgradeRolledBack,
		TargetVersion: "v2026.10.21",
		ReasonCode:    &reason,
		CreatedAt:     base,
		SentAt:        &sent,
		StagedAt:      &staged,
		FinishedAt:    &finished,
	}
	j := upgradeJobView(m)
	if j.ID != m.ID || j.Status != m.Status || j.TargetVersion != m.TargetVersion || j.ReasonCode != m.ReasonCode {
		t.Fatalf("字段不对: %+v", j)
	}
	if !j.UpdatedAt.Equal(finished) {
		t.Fatalf("UpdatedAt=%v want %v", j.UpdatedAt, finished)
	}

	m2 := model.ServerUpgrade{CreatedAt: base, SentAt: &sent}
	if !upgradeJobView(m2).UpdatedAt.Equal(sent) {
		t.Fatal("应取 sent")
	}
	m3 := model.ServerUpgrade{CreatedAt: base}
	if !upgradeJobView(m3).UpdatedAt.Equal(base) {
		t.Fatal("只有 created")
	}
}

func TestPdndTargetReasonText(t *testing.T) {
	if pdndTargetReasonText(UpgradeBlockManifestMissing) != "面板上没有节点端发布清单" {
		t.Fatal("manifest_missing")
	}
	if pdndTargetReasonText(UpgradeBlockSignatureMissing) != "面板上没有有效的发布清单签名" {
		t.Fatal("signature_missing")
	}
	if pdndTargetReasonText(UpgradeBlockManifestInvalid) != "发布清单格式不对" {
		t.Fatal("manifest_invalid")
	}
	if pdndTargetReasonText(UpgradeBlockBinaryMismatch) != "面板托管的节点端程序与发布清单不符" {
		t.Fatal("binary_mismatch")
	}
	if pdndTargetReasonText("custom_code") != "custom_code" {
		t.Fatal("未知码应原样")
	}
}

// 多机服务器：每台连着的机器各自判，能升的都在计划里；有任务没结束的那台不重发，别的照升
func TestServerUpgradePlanPerMachine(t *testing.T) {
	target := upgradeTestTarget()
	srv := UpgradeServer{ID: uuid.MustParse("018e0000-0000-7000-8000-0000000000a0"), Ready: true}
	mainID := srv.ID
	extra1 := uuid.MustParse("018e0000-0000-7000-8000-0000000000a1")
	extra2 := uuid.MustParse("018e0000-0000-7000-8000-0000000000a2")
	old := strings.Repeat("b", 64)
	cur := strings.Repeat("a", 64) // 等于目标摘要
	mk := func(id uuid.UUID, sha *string) SessionUpgradeInfo {
		return SessionUpgradeInfo{InstanceID: id, UpgradeV1: true, BuildSerial: 1, Arch: "amd64", BinarySHA256: sha}
	}

	// 主机器已是最新、两台加进来的机器在旧版：两台加进来的都要升
	plan, reason := serverUpgradePlan(target, srv, []SessionUpgradeInfo{mk(mainID, &cur), mk(extra1, &old), mk(extra2, &old)}, nil, nil)
	if reason != "" || len(plan) != 2 || plan[0].Session.InstanceID != extra1 || plan[1].Session.InstanceID != extra2 {
		t.Fatalf("应升两台加进来的机器：reason=%q plan=%+v", reason, plan)
	}

	// extra1 有未结束任务：只升 extra2
	plan, reason = serverUpgradePlan(target, srv, []SessionUpgradeInfo{mk(mainID, &cur), mk(extra1, &old), mk(extra2, &old)}, map[uuid.UUID]bool{extra1: true}, nil)
	if reason != "" || len(plan) != 1 || plan[0].Session.InstanceID != extra2 {
		t.Fatalf("有任务的那台不重发：reason=%q plan=%+v", reason, plan)
	}

	// 都不能升：正在升级的原因压过已是最新
	_, reason = serverUpgradePlan(target, srv, []SessionUpgradeInfo{mk(mainID, &cur), mk(extra1, &old)}, map[uuid.UUID]bool{extra1: true}, nil)
	if reason != UpgradeBlockInProgress {
		t.Fatalf("应显示 in_progress，得 %q", reason)
	}
	// 要人处理的原因（不支持在线升级）压过已是最新：一台旧节点藏在最新的主机器后面也要看得见
	noSup := mk(extra1, &old)
	noSup.UpgradeV1 = false
	_, reason = serverUpgradePlan(target, srv, []SessionUpgradeInfo{mk(mainID, &cur), noSup}, nil, nil)
	if reason != UpgradeBlockNoSupport {
		t.Fatalf("应显示 no_upgrade_support，得 %q", reason)
	}
	// 一台都没连着：not_connected；有机器的任务没结束时 in_progress
	if _, reason = serverUpgradePlan(target, srv, nil, nil, nil); reason != UpgradeBlockNotConnected {
		t.Fatalf("没连着应 not_connected，得 %q", reason)
	}
	if _, reason = serverUpgradePlan(target, srv, nil, map[uuid.UUID]bool{extra1: true}, nil); reason != UpgradeBlockInProgress {
		t.Fatalf("没连着但有任务没结束应 in_progress，得 %q", reason)
	}

	// 按机器升级：只看选中的机器，没选中的旧版机器不进计划
	three := []SessionUpgradeInfo{mk(mainID, &cur), mk(extra1, &old), mk(extra2, &old)}
	plan, reason = serverUpgradePlan(target, srv, three, nil, map[uuid.UUID]bool{extra2: true})
	if reason != "" || len(plan) != 1 || plan[0].Session.InstanceID != extra2 {
		t.Fatalf("只选 extra2 应只升它：reason=%q plan=%+v", reason, plan)
	}
	// 没选中的那台有任务没结束，不挡选中的
	plan, reason = serverUpgradePlan(target, srv, three, map[uuid.UUID]bool{extra1: true}, map[uuid.UUID]bool{extra2: true})
	if reason != "" || len(plan) != 1 || plan[0].Session.InstanceID != extra2 {
		t.Fatalf("别的机器的任务不该挡住选中的：reason=%q plan=%+v", reason, plan)
	}
	// 只选已是最新的主机器：不能顺带升别的旧机器
	if plan, reason = serverUpgradePlan(target, srv, three, nil, map[uuid.UUID]bool{mainID: true}); reason != UpgradeBlockUpToDate || len(plan) != 0 {
		t.Fatalf("只选主机器应 up_to_date、不升别的：reason=%q plan=%+v", reason, plan)
	}
	// 选中的机器没连着：not_connected；它有任务没结束：in_progress
	stranger := uuid.MustParse("018e0000-0000-7000-8000-0000000000af")
	if _, reason = serverUpgradePlan(target, srv, three, nil, map[uuid.UUID]bool{stranger: true}); reason != UpgradeBlockNotConnected {
		t.Fatalf("选中的机器没连着应 not_connected，得 %q", reason)
	}
	if _, reason = serverUpgradePlan(target, srv, three[:1], map[uuid.UUID]bool{extra1: true}, map[uuid.UUID]bool{extra1: true}); reason != UpgradeBlockInProgress {
		t.Fatalf("选中的机器没连着但任务没结束应 in_progress，得 %q", reason)
	}
}

// 汇总一台服务器几台机器的任务：只看最晚那次发起与没结束的，最要紧的那台说了算
func TestRollupJobs(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	reason := func(s string) *string { return &s }
	fin := func(d time.Duration) *time.Time { x := t1.Add(d); return &x }
	row := func(st string, created time.Time, rc *string, finished *time.Time, ver string) model.ServerUpgrade {
		return model.ServerUpgrade{ID: uuid.New(), Status: st, CreatedAt: created, ReasonCode: rc, FinishedAt: finished, TargetVersion: ver}
	}

	if _, ok := rollupJobs(nil); ok {
		t.Fatal("没有任务应返回 false")
	}

	// 上一个版本的发起里一台失败过，这次发起两台都成功：显示成功（别的版本的旧失败不算）
	j, _ := rollupJobs([]model.ServerUpgrade{
		row(UpgradeSucceeded, t1, nil, fin(2*time.Minute), "v2"),
		row(UpgradeSucceeded, t1, nil, fin(time.Minute), "v2"),
		row(UpgradeFailed, t0, reason("download_failed"), fin(-30*time.Minute), "v1"),
	})
	if j.Status != UpgradeSucceeded || j.TargetVersion != "v2" || !j.UpdatedAt.Equal(t1.Add(2*time.Minute)) {
		t.Fatalf("全部成功: %+v", j)
	}

	// 这次发起一台成功、一台装回旧版：显示装回旧版
	rb := row(UpgradeRolledBack, t1, reason("confirm_timeout"), fin(time.Minute), "v2")
	j, _ = rollupJobs([]model.ServerUpgrade{row(UpgradeSucceeded, t1, nil, fin(2*time.Minute), "v2"), rb})
	if j.Status != UpgradeRolledBack || j.ID != rb.ID || *j.ReasonCode != "confirm_timeout" {
		t.Fatalf("一台装回旧版: %+v", j)
	}

	// 装回旧版失败压过超时，超时压过普通失败
	rf := row(UpgradeFailed, t1, reason("rollback_failed"), fin(time.Minute), "v2")
	j, _ = rollupJobs([]model.ServerUpgrade{row(UpgradeTimedOut, t1, nil, fin(time.Minute), "v2"), rf, row(UpgradeFailed, t1, reason("apply_failed"), fin(time.Minute), "v2")})
	if j.ID != rf.ID {
		t.Fatalf("rollback_failed 应排最前: %+v", j)
	}

	// 重叠发起：第一次给两台，第二次只补另一台；第一次那台后来报装回旧版失败，第二次那台成功：仍显示失败
	rfEarly := row(UpgradeFailed, t0, reason("rollback_failed"), fin(time.Minute), "v2")
	j, _ = rollupJobs([]model.ServerUpgrade{rfEarly, row(UpgradeSucceeded, t1, nil, fin(2*time.Minute), "v2")})
	if j.ID != rfEarly.ID || j.Status != UpgradeFailed {
		t.Fatalf("较早那次的失败不该被后来的成功盖掉: %+v", j)
	}

	// 一台还在升（较早那次发起的、没结束），另一台这次已成功：显示还在升，目标版本取最晚那次发起的
	j, _ = rollupJobs([]model.ServerUpgrade{row(UpgradeStaged, t0, nil, nil, "v1"), row(UpgradeSucceeded, t1, nil, fin(time.Minute), "v2")})
	if j.Status != UpgradeStaged || j.TargetVersion != "v2" {
		t.Fatalf("还有没结束的: %+v", j)
	}
}
