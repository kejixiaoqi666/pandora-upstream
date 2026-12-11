package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newRevertEnv 模拟一次在线升级成功一小时后的机器：装着新版，.prev 是一小时前换下来的旧版。
func newRevertEnv(t *testing.T) *helperEnv {
	t.Helper()
	e := newHelperEnv(t)
	if err := os.WriteFile(e.bin, []byte(helperNewBin), 0o755); err != nil {
		t.Fatal(err)
	}
	e.writePrev(helperOldBin, e.now.Add(-time.Hour))
	return e
}

func (e *helperEnv) writePrev(content string, mod time.Time) {
	e.t.Helper()
	prev := e.bin + ".prev"
	if err := os.WriteFile(prev, []byte(content), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Chtimes(prev, mod, mod); err != nil {
		e.t.Fatal(err)
	}
}

// stageRevert 只写 revert 请求，不写任何暂存件（Agent.Revert 的写法）。
func (e *helperEnv) stageRevert() {
	e.t.Helper()
	raw, _ := json.Marshal(Request{JobID: e.jobID, ConfirmWithinSec: 180, Revert: true})
	if err := os.WriteFile(filepath.Join(e.upgradeDir(), FileRequest), raw, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// writeHealthySHA 模拟装回去的那一版连上面板后写的 healthy。
func (e *helperEnv) writeHealthySHA(sha string) error {
	state, err := openStateDir(e.parent)
	if err != nil {
		return err
	}
	defer state.Close()
	raw, _ := json.Marshal(Marker{JobID: e.jobID, SHA256: sha})
	return writeState(state, FileHealthy, raw)
}

func (e *helperEnv) assertPrevWant(want string) {
	e.t.Helper()
	b, err := os.ReadFile(e.bin + ".prev")
	if err != nil {
		e.t.Fatal(err)
	}
	if string(b) != want {
		e.t.Fatalf(".prev content %q, want %q", b, want)
	}
}

func (e *helperEnv) readReverted() (string, bool) {
	e.t.Helper()
	raw, err := os.ReadFile(filepath.Join(e.work, FileReverted))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	var r revertedRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		e.t.Fatal(err)
	}
	return r.SHA256, true
}

// assertWorkOnlyReverted：任务收尾后工作区只剩 reverted（或什么都没有）。
func (e *helperEnv) assertWorkOnlyReverted() {
	e.t.Helper()
	entries, err := os.ReadDir(e.work)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, en := range entries {
		if en.Name() != FileReverted {
			e.t.Fatalf("work dir still has %s", en.Name())
		}
	}
}

// 退回成功：装回旧版、.prev 变成退回前的新版、记下 reverted=新版、不写结果文件、只重启一次。
// 请求里没有暂存件，也不能被当成「暂存文件不可用」。
func TestHelperRevert_Success(t *testing.T) {
	e := newRevertEnv(t)
	oldSHA := sha256HexOf(helperOldBin)
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthySHA(oldSHA)
		}
		return nil
	}
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	e.assertPrevWant(helperNewBin)
	if got, ok := e.readReverted(); !ok || got != e.newSHA {
		t.Fatalf("reverted = %q（存在 %v），want 新版摘要 %q", got, ok, e.newSHA)
	}
	if res, err := e.readResult(); err == nil {
		t.Fatalf("成功不应写结果文件，得 %+v", res)
	}
	e.assertStateCleared()
	e.assertWorkOnlyReverted()
	if e.fake.restarts != 1 {
		t.Fatalf("restarts %d, want 1", e.fake.restarts)
	}
}

// 退回后确认超时：再装回退回前的新版，结局 ROLLED_BACK/confirm_timeout。
func TestHelperRevert_ConfirmTimeoutReinstallsCurrent(t *testing.T) {
	e := newRevertEnv(t)
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperNewBin)
	res, err := e.readResult()
	if err != nil {
		t.Fatal(err)
	}
	if res.JobID != e.jobID || res.Phase != PhaseRolledBack || res.ReasonCode != ReasonConfirmTimeout {
		t.Fatalf("result %+v", res)
	}
	if e.fake.restarts != 2 {
		t.Fatalf("restarts %d, want 2", e.fake.restarts)
	}
	// 装回新版用的就是 .prev（退回前那一版），之后 .prev 与现在相同：不能再经通道退（旧版 180 秒都没连上面板），
	// 要退只能重跑接入命令；reverted 在动文件之前写的是退回前那一版
	e.assertPrevWant(helperNewBin)
	if got, ok := e.readReverted(); !ok || got != e.newSHA {
		t.Fatalf("reverted = %q（存在 %v），want 退回前那一版", got, ok)
	}
	e.assertWorkOnlyReverted()
}

// 不能退回的几种情况：不动二进制与 .prev、不重启，结局 FAILED/apply_failed。
func TestHelperRevert_Rejected(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(e *helperEnv)
		prev   string // 跑完后 .prev 应有的内容；空 = 不存在
		detail string
	}{
		{
			name:   "没有 .prev",
			setup:  func(e *helperEnv) { _ = os.Remove(e.bin + ".prev") },
			detail: "没有可退回的上一版",
		},
		{
			name:   ".prev 与现在相同",
			setup:  func(e *helperEnv) { e.writePrev(helperNewBin, e.now.Add(-time.Hour)) },
			prev:   helperNewBin,
			detail: "同一版",
		},
		{
			name:   ".prev 超过 48 小时",
			setup:  func(e *helperEnv) { e.writePrev(helperOldBin, e.now.Add(-RevertWindow-time.Minute)) },
			prev:   helperOldBin,
			detail: "48 小时",
		},
		{
			name:   ".prev 修改时间在未来",
			setup:  func(e *helperEnv) { e.writePrev(helperOldBin, e.now.Add(10*time.Minute)) },
			prev:   helperOldBin,
			detail: "48 小时",
		},
		{
			name: ".prev 是上次退回换下来的那一版",
			setup: func(e *helperEnv) {
				raw, _ := json.Marshal(revertedRecord{SHA256: sha256HexOf(helperOldBin)})
				if err := os.WriteFile(filepath.Join(e.work, FileReverted), raw, 0o600); err != nil {
					e.t.Fatal(err)
				}
			},
			prev:   helperOldBin,
			detail: "上次退回",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newRevertEnv(t)
			tc.setup(e)
			e.stageRevert()
			if err := e.helper.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.assertBinWant(helperNewBin)
			if tc.prev == "" {
				if _, err := os.Lstat(e.bin + ".prev"); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf(".prev 不该出现：%v", err)
				}
			} else {
				e.assertPrevWant(tc.prev)
			}
			if e.fake.restarts != 0 {
				t.Fatalf("restarts %d, want 0", e.fake.restarts)
			}
			res, err := e.readResult()
			if err != nil {
				t.Fatal(err)
			}
			if res.JobID != e.jobID || res.Phase != PhaseFailed || res.ReasonCode != ReasonApplyFailed || !strings.Contains(res.Detail, tc.detail) {
				t.Fatalf("result %+v，want FAILED/apply_failed 含 %q", res, tc.detail)
			}
			if _, err := os.Lstat(filepath.Join(e.upgradeDir(), FileRequest)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("request 应从暂存区删掉")
			}
			e.assertWorkOnlyReverted()
		})
	}
}

// 暂存区残留的 next/manifest/signature（内容随便）对退回不算错：照样退回，而且都不留在暂存区和工作区。
func TestHelperRevert_IgnoresStagedFiles(t *testing.T) {
	e := newRevertEnv(t)
	oldSHA := sha256HexOf(helperOldBin)
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthySHA(oldSHA)
		}
		return nil
	}
	for _, name := range []string{FileNext, FileManifest, FileSignature} {
		if err := os.WriteFile(filepath.Join(e.upgradeDir(), name), []byte("junk"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	if res, err := e.readResult(); err == nil {
		t.Fatalf("不应有结果文件，得 %+v", res)
	}
	e.assertStateCleared()
	e.assertWorkOnlyReverted()
}

// 退回成功后紧接着再要退回：.prev 此时是刚换下来的新版，reverted 记着它，必须拒绝，免得来回翻。
func TestHelperRevert_SecondRevertRefused(t *testing.T) {
	e := newRevertEnv(t)
	oldSHA := sha256HexOf(helperOldBin)
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthySHA(oldSHA)
		}
		return nil
	}
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)

	// 拷出的 .prev 带真实时钟的修改时间；挪回假时钟里的「刚才」，只让 reverted 这一条起作用
	prev := e.bin + ".prev"
	if err := os.Chtimes(prev, e.now, e.now); err != nil {
		t.Fatal(err)
	}
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	e.assertPrevWant(helperNewBin)
	if e.fake.restarts != 1 {
		t.Fatalf("restarts %d, want 1（第二次不应重启）", e.fake.restarts)
	}
	res, err := e.readResult()
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != PhaseFailed || res.ReasonCode != ReasonApplyFailed || !strings.Contains(res.Detail, "上次退回") {
		t.Fatalf("result %+v", res)
	}
}

// 退回换上旧版后助手被打断：续做（此时 path 单元跑的 .prev 是退回前那一版）照常确认，成功后记下 reverted。
func TestHelperRevert_ResumeAfterSwapRecordsReverted(t *testing.T) {
	e := newHelperEnv(t) // bin 是旧版
	oldSHA := sha256HexOf(helperOldBin)
	e.writePrev(helperNewBin, e.now)
	writeWorkRecord(t, e.work, workRecord{
		JobID: e.jobID, TargetSHA256: oldSHA, PrevSHA256: e.newSHA,
		ConfirmWithinSec: 180, StartedAt: e.now.Unix(), Stage: stageInstalling, Revert: true,
	})
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthySHA(oldSHA)
		}
		return nil
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	if got, ok := e.readReverted(); !ok || got != e.newSHA {
		t.Fatalf("reverted = %q（存在 %v），want %q", got, ok, e.newSHA)
	}
	if e.fake.restarts != 1 {
		t.Fatalf("restarts %d, want 1", e.fake.restarts)
	}
	e.assertWorkOnlyReverted()
}

// reverted 不属于哪一次任务：坏 request 触发的清空工作区不能把它一起删掉。
func TestHelperRevert_RevertedSurvivesWorkCleanup(t *testing.T) {
	e := newRevertEnv(t)
	raw, _ := json.Marshal(revertedRecord{SHA256: e.newSHA})
	if err := os.WriteFile(filepath.Join(e.work, FileReverted), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.upgradeDir(), FileRequest), []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, ok := e.readReverted(); !ok || got != e.newSHA {
		t.Fatalf("reverted 被清掉了：%q %v", got, ok)
	}
	e.assertWorkOnlyReverted()
}

// 正常升级成功后清掉退回记录：B 退回 A、再升 A→B→C 之后，C 退回 B 是合法的，不能被残留的 reverted=B 挡住。
func TestHelperUpgradeSuccessClearsReverted(t *testing.T) {
	e := newHelperEnv(t)
	raw, err := json.Marshal(revertedRecord{SHA256: e.newSHA})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.work, FileReverted), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthy()
		}
		return nil
	}
	e.stage()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperNewBin)
	if got, ok := e.readReverted(); ok {
		t.Fatalf("正常升级成功后 reverted 应被清掉，还剩 %q", got)
	}
}

// 退回在「.prev 已拷成退回前那一版」之后、换装之前被打断（bin=新、.prev=新、.new=旧）：续做要把换装做完，
// 不能把 .new（旧版唯一的一份）当半截文件删掉（oracle 审出的致命问题 1）。
func TestHelperRevert_ResumeBeforeSwap(t *testing.T) {
	e := newHelperEnv(t)
	oldSHA := sha256HexOf(helperOldBin)
	if err := os.WriteFile(e.bin, []byte(helperNewBin), 0o755); err != nil {
		t.Fatal(err)
	}
	e.writePrev(helperNewBin, e.now)
	if err := os.WriteFile(e.bin+".new", []byte(helperOldBin), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWorkRecord(t, e.work, workRecord{
		JobID: e.jobID, TargetSHA256: oldSHA, PrevSHA256: e.newSHA,
		ConfirmWithinSec: 180, StartedAt: e.now.Unix(), Stage: stageInstalling, Revert: true,
	})
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			return e.writeHealthySHA(oldSHA)
		}
		return nil
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	e.assertPrevWant(helperNewBin)
	if _, err := e.readResult(); err == nil {
		t.Fatal("续做完成退回后不应写失败结果")
	}
}

// 写不上 reverted 时不退（oracle 审出的致命问题 3）：否则退回成功后没有记录，再写一条 revert 请求就能把新版翻回来。
func TestHelperRevert_RefusedWhenRecordUnwritable(t *testing.T) {
	e := newRevertEnv(t)
	// reverted.tmp 占成目录：读 reverted 照常是「没有记录」，写时 writeFileSync 打不开 .tmp 而失败
	if err := os.MkdirAll(filepath.Join(e.work, FileReverted+".tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.stageRevert()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperNewBin)
	e.assertPrevWant(helperOldBin)
	if e.fake.restarts != 0 {
		t.Fatalf("restarts %d, want 0", e.fake.restarts)
	}
	res, err := e.readResult()
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != PhaseFailed || res.ReasonCode != ReasonApplyFailed {
		t.Fatalf("result %+v", res)
	}
}
