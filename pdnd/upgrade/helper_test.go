package upgrade

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	helperOldBin = "old-binary"
	helperNewBin = "new-binary"
)

type helperEnv struct {
	t      *testing.T
	parent string
	work   string
	bin    string
	jobID  string
	pub    ed25519.PublicKey
	priv   ed25519.PrivateKey
	newSHA string
	fake   *fakeService
	now    time.Time
	helper *Helper
}

type fakeService struct {
	restarts    int
	onRestart   func(n int) error
	failRestart int // 第 n 次 Restart 返回错误，0 表示不失败
}

func (f *fakeService) Restart(ctx context.Context, unit string) error {
	f.restarts++
	if f.failRestart > 0 && f.restarts == f.failRestart {
		return errors.New("restart failed")
	}
	if f.onRestart != nil {
		return f.onRestart(f.restarts)
	}
	return nil
}

func sha256HexOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newHelperEnv(t *testing.T) *helperEnv {
	t.Helper()
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	upgrade := filepath.Join(parent, StateSubdir)
	work := filepath.Join(root, "work")
	binDir := filepath.Join(root, "bin")
	bin := filepath.Join(binDir, "pandora-native")

	if err := os.MkdirAll(upgrade, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(helperOldBin), 0o755); err != nil {
		t.Fatal(err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	fake := &fakeService{}
	start := time.Unix(1_700_000_000, 0)
	e := &helperEnv{
		t:      t,
		parent: parent,
		work:   work,
		bin:    bin,
		jobID:  "550e8400-e29b-41d4-a716-446655440000",
		pub:    pub,
		priv:   priv,
		newSHA: sha256HexOf(helperNewBin),
		fake:   fake,
		now:    start,
	}
	e.helper = &Helper{
		StateParent:  parent,
		WorkDir:      work,
		BinPath:      bin,
		Keyring:      NewKeyring(pub),
		BuildSerial:  100,
		GOARCH:       runtime.GOARCH,
		Service:      fake,
		Now:          func() time.Time { return e.now },
		Sleep:        e.advanceSleep,
		PollInterval: time.Second,
	}
	return e
}

func (e *helperEnv) advanceSleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.now = e.now.Add(d)
	return nil
}

func (e *helperEnv) manifestBytes() []byte {
	m := Manifest{
		Schema:  1,
		Version: "v2026.10.21",
		Serial:  200,
		Artifacts: map[string]Artifact{
			ArchKey(runtime.GOARCH): {
				File:   "pandora-native-linux",
				SHA256: e.newSHA,
			},
		},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		e.t.Fatal(err)
	}
	return raw
}

func (e *helperEnv) stage() {
	e.stageTo(filepath.Join(e.parent, StateSubdir))
}

func (e *helperEnv) stageTo(upgradeDir string) {
	req := Request{JobID: e.jobID, ConfirmWithinSec: 180}
	reqRaw, _ := json.Marshal(req)
	paths := map[string][]byte{
		FileRequest:   reqRaw,
		FileNext:      []byte(helperNewBin),
		FileManifest:  e.manifestBytes(),
		FileSignature: helperSign(e.t, e.priv, e.pub, e.manifestBytes()),
	}
	for name, data := range paths {
		if err := os.WriteFile(filepath.Join(upgradeDir, name), data, 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *helperEnv) upgradeDir() string {
	return filepath.Join(e.parent, StateSubdir)
}

func (e *helperEnv) writeHealthy() error {
	state, err := openStateDir(e.parent)
	if err != nil {
		return err
	}
	defer state.Close()
	raw, _ := json.Marshal(Marker{JobID: e.jobID, SHA256: e.newSHA})
	return writeState(state, FileHealthy, raw)
}

func (e *helperEnv) readResult() (*Result, error) {
	state, err := openStateDir(e.parent)
	if err != nil {
		return nil, err
	}
	defer state.Close()
	raw, err := readState(state, FileResult, MaxSmallFileBytes)
	if err != nil {
		return nil, err
	}
	var res Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (e *helperEnv) assertBinWant(want string) {
	b, err := os.ReadFile(e.bin)
	if err != nil {
		e.t.Fatal(err)
	}
	if string(b) != want {
		e.t.Fatalf("bin content %q, want %q", b, want)
	}
}

func (e *helperEnv) assertWorkEmpty() {
	entries, err := os.ReadDir(e.work)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.t.Fatal(err)
	}
	if len(entries) > 0 {
		e.t.Fatalf("work dir not empty: %v", entries)
	}
}

func (e *helperEnv) assertStateCleared() {
	dir := e.upgradeDir()
	for _, name := range []string{FileRequest, FileNext, FileManifest, FileSignature, FileApplying, FileHealthy, FileResult} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			e.t.Fatalf("state still has %s", name)
		} else if !errors.Is(err, fs.ErrNotExist) {
			e.t.Fatal(err)
		}
	}
}

func TestHelper_Success(t *testing.T) {
	e := newHelperEnv(t)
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
	prev, err := os.ReadFile(e.bin + ".prev")
	if err != nil || string(prev) != helperOldBin {
		t.Fatalf(".prev: %v content %q", err, prev)
	}
	e.assertStateCleared()
	e.assertWorkEmpty()
	if e.fake.restarts != 1 {
		t.Fatalf("restarts %d, want 1", e.fake.restarts)
	}
}

func TestHelper_ConfirmTimeout(t *testing.T) {
	e := newHelperEnv(t)
	e.stage()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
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
	e.assertWorkEmpty()
}

func TestHelper_HealthyWrongSHA(t *testing.T) {
	e := newHelperEnv(t)
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			state, err := openStateDir(e.parent)
			if err != nil {
				return err
			}
			defer state.Close()
			raw, _ := json.Marshal(Marker{JobID: e.jobID, SHA256: strings.Repeat("0", 64)})
			return writeState(state, FileHealthy, raw)
		}
		return nil
	}
	e.stage()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	res, _ := e.readResult()
	if res == nil || res.ReasonCode != ReasonConfirmTimeout {
		t.Fatalf("result %+v", res)
	}
}

func TestHelper_RollbackPrevMissing(t *testing.T) {
	e := newHelperEnv(t)
	e.fake.onRestart = func(n int) error {
		if n == 1 {
			_ = os.Remove(e.bin + ".prev")
		}
		return nil
	}
	e.stage()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperNewBin)
	res, err := e.readResult()
	if err != nil {
		t.Fatal(err)
	}
	if res.ReasonCode != ReasonRollbackFailed || res.Phase != PhaseFailed {
		t.Fatalf("result %+v", res)
	}
	e.assertWorkEmpty()
}

func TestHelper_FirstRestartFails(t *testing.T) {
	e := newHelperEnv(t)
	e.fake.failRestart = 1
	e.stage()
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	res, _ := e.readResult()
	if res == nil || res.ReasonCode != ReasonApplyFailed {
		t.Fatalf("result %+v", res)
	}
	if e.fake.restarts != 2 {
		t.Fatalf("restarts %d, want 2", e.fake.restarts)
	}
}

func TestHelper_ValidationFailures(t *testing.T) {
	cases := []struct {
		name        string
		mutate      func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte)
		buildSerial uint64
		goarch      string
		wantCode    string
	}{
		{
			name: "bad signature",
			mutate: func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte) {
				return manifest, []byte("not-json")
			},
			wantCode: ReasonSignatureInvalid,
		},
		{
			name:        "serial not newer build 200",
			buildSerial: 200,
			mutate: func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte) {
				return manifest, sig
			},
			wantCode: ReasonSerialNotNewer,
		},
		{
			name:        "dev build serial 0",
			buildSerial: 0,
			mutate: func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte) {
				return manifest, sig
			},
			wantCode: ReasonSerialNotNewer,
		},
		{
			name: "missing arch",
			mutate: func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte) {
				m := Manifest{
					Schema: 1, Version: "v1", Serial: 200,
					Artifacts: map[string]Artifact{
						ArchKey("other-" + runtime.GOARCH): {File: "bin", SHA256: e.newSHA}, // 本机架构之外的一项
					},
				}
				raw, _ := json.Marshal(m)
				return raw, helperSign(e.t, e.priv, e.pub, raw)
			},
			wantCode: ReasonManifestInvalid,
		},
		{
			name: "sha256 mismatch",
			mutate: func(e *helperEnv, manifest []byte, sig []byte) ([]byte, []byte) {
				return manifest, sig
			},
			wantCode: ReasonSHA256Mismatch,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHelperEnv(t)
			if tc.buildSerial != 0 {
				e.helper.BuildSerial = tc.buildSerial
			}
			if tc.name == "dev build serial 0" {
				e.helper.BuildSerial = 0
			}
			manifest := e.manifestBytes()
			sig := helperSign(t, e.priv, e.pub, manifest)
			manifest, sig = tc.mutate(e, manifest, sig)

			req := Request{JobID: e.jobID, ConfirmWithinSec: 180}
			reqRaw, _ := json.Marshal(req)
			dir := e.upgradeDir()
			nextBody := helperNewBin
			if tc.name == "sha256 mismatch" {
				nextBody = "tampered-binary"
			}
			for name, data := range map[string][]byte{
				FileRequest: reqRaw, FileNext: []byte(nextBody), FileManifest: manifest, FileSignature: sig,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if err := e.helper.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.assertBinWant(helperOldBin)
			if e.fake.restarts != 0 {
				t.Fatalf("restarts %d", e.fake.restarts)
			}
			res, err := e.readResult()
			if err != nil {
				t.Fatal(err)
			}
			if res.ReasonCode != tc.wantCode {
				t.Fatalf("code %q want %q", res.ReasonCode, tc.wantCode)
			}
			for _, name := range []string{FileRequest, FileNext, FileManifest, FileSignature} {
				if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("state still has %s", name)
				}
			}
		})
	}
}

func TestHelper_NextSymlink(t *testing.T) {
	e := newHelperEnv(t)
	dir := e.upgradeDir()
	target := filepath.Join(e.t.TempDir(), "evil-next")
	if err := os.WriteFile(target, []byte(helperNewBin), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, FileNext)); err != nil {
		t.Fatal(err)
	}
	req := Request{JobID: e.jobID, ConfirmWithinSec: 180}
	reqRaw, _ := json.Marshal(req)
	manifest := e.manifestBytes()
	sig := helperSign(t, e.priv, e.pub, manifest)
	for name, data := range map[string][]byte{
		FileRequest: reqRaw, FileManifest: manifest, FileSignature: sig,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	if e.fake.restarts != 0 {
		t.Fatalf("restarts %d", e.fake.restarts)
	}
	res, _ := e.readResult()
	if res == nil || res.ReasonCode != ReasonApplyFailed {
		t.Fatalf("result %+v", res)
	}
}

func TestHelper_RequestSymlink(t *testing.T) {
	e := newHelperEnv(t)
	dir := e.upgradeDir()
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, FileRequest)); err != nil {
		t.Fatal(err)
	}
	manifest := e.manifestBytes()
	sig := helperSign(t, e.priv, e.pub, manifest)
	for name, data := range map[string][]byte{
		FileNext: []byte(helperNewBin), FileManifest: manifest, FileSignature: sig,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.assertBinWant(helperOldBin)
	if e.fake.restarts != 0 {
		t.Fatalf("restarts %d", e.fake.restarts)
	}
	if _, err := os.Lstat(filepath.Join(dir, FileResult)); err == nil {
		t.Fatal("unexpected result file")
	}
	if _, err := os.Lstat(filepath.Join(dir, FileRequest)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("request should be removed from state")
	}
}

func TestHelper_NoOp(t *testing.T) {
	e := newHelperEnv(t)
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.fake.restarts != 0 {
		t.Fatal("unexpected restart")
	}
	e.assertBinWant(helperOldBin)

	missingParent := filepath.Join(e.t.TempDir(), "no-state")
	h := *e.helper
	h.StateParent = missingParent
	if err := h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHelper_StateDirSymlink(t *testing.T) {
	e := newHelperEnv(t)
	realDir := filepath.Join(e.t.TempDir(), "real-upgrade")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.stageTo(realDir)
	upgrade := e.upgradeDir()
	_ = os.RemoveAll(upgrade)
	if err := os.Symlink(realDir, upgrade); err != nil {
		t.Fatal(err)
	}
	if err := e.helper.Run(context.Background()); err == nil {
		t.Fatal("expected openStateDir to fail on symlink upgrade dir")
	}
	e.assertBinWant(helperOldBin)
	if e.fake.restarts != 0 {
		t.Fatalf("restarts %d", e.fake.restarts)
	}
	for _, name := range []string{FileRequest, FileNext, FileManifest, FileSignature} {
		if _, err := os.Lstat(filepath.Join(realDir, name)); errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("real dir lost %s", name)
		}
	}
}

// 暂存 applying 写不了：新进程不会写 healthy，重启只会白断一次再回退。应不重启、直接装回旧版，结局 apply_failed。
func TestHelper_MarkerWriteFailsRollsBackWithoutRestart(t *testing.T) {
	e := newHelperEnv(t)
	e.stage()
	// .applying.tmp 是非空目录：writeState 删不掉，O_EXCL 建不了
	blocker := filepath.Join(e.parent, StateSubdir, "."+FileApplying+".tmp")
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.fake.restarts != 0 {
		t.Fatalf("restarts %d, want 0", e.fake.restarts)
	}
	e.assertBinWant(helperOldBin)
	res, err := e.readResult()
	if err != nil {
		t.Fatal(err)
	}
	if res.JobID != e.jobID || res.Phase != PhaseFailed || res.ReasonCode != ReasonApplyFailed || !strings.Contains(res.Detail, "确认标记") {
		t.Fatalf("result %+v", res)
	}
	e.assertWorkEmpty()
}

// reloadService 走热交接：Reload 返回 err（模拟 systemctl reload 退出 1），Restart 仍记在 fakeService 上；
// why 非空时像节点进程那样在交接失败时把原因写进 dir 下的 FileHandoverError。
type reloadService struct {
	*fakeService
	err      error
	dir, why string
}

func (r reloadService) Reload(context.Context, string) (bool, error) {
	if r.why != "" {
		if err := os.WriteFile(filepath.Join(r.dir, FileHandoverError), []byte(r.why), 0o600); err != nil {
			return true, err
		}
	}
	return true, r.err
}

// 交接失败或确认超时装回旧版后，这台机器要马上能再升：节点自检不能把 .prev 报成 invalid
// （面板 preflightView 见 invalid 就判 backup_invalid 挡住下一次）。更早的 .prev 原样放回（摘要与修改时间都不变，
// 退回窗口不被续期）；原来没有 .prev 的，回退后也不留一份与现装相同的副本。
func TestHelper_RollbackKeepsMachineUpgradeable(t *testing.T) {
	const older = "older-binary"
	olderAt := time.Now().Add(-10 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name      string
		reloadErr error
		prior     bool
		phase     string
		blockNew  bool // 现装已拷成 .prev 之后、换装之前失败（写不了 .new）
	}{
		{"交接失败/有更早副本", errors.New("systemctl reload: exit status 1"), true, PhaseFailed, false},
		{"交接失败/首次升级", errors.New("systemctl reload: exit status 1"), false, PhaseFailed, false},
		{"确认超时/有更早副本", nil, true, PhaseRolledBack, false},
		{"确认超时/首次升级", nil, false, PhaseRolledBack, false},
		{"换装前失败/有更早副本", nil, true, PhaseFailed, true},
		{"换装前失败/首次升级", nil, false, PhaseFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newHelperEnv(t)
			// 交接失败的原因进详情；上一次 reload 留下的旧原因不能混进来
			const why, stale = "新进程 20s 内没连上面板 primary：第 1 次 grpc …（卡在这一步）", "上一次留下的"
			svc := reloadService{fakeService: e.fake, err: tc.reloadErr, dir: e.upgradeDir()}
			if tc.prior {
				svc.why = why
			}
			e.helper.Service = svc
			if err := os.WriteFile(filepath.Join(e.upgradeDir(), FileHandoverError), []byte(stale), 0o600); err != nil {
				t.Fatal(err)
			}
			prev := e.bin + ".prev"
			if tc.prior {
				if err := os.WriteFile(prev, []byte(older), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(prev, olderAt, olderAt); err != nil {
					t.Fatal(err)
				}
			}
			if tc.blockNew {
				// .new.tmp 是非空目录：拷 .new 时建不了临时文件
				if err := os.MkdirAll(filepath.Join(e.bin+".new.tmp", "x"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			e.stage()
			if err := e.helper.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.assertBinWant(helperOldBin)
			res, err := e.readResult()
			if err != nil || res.Phase != tc.phase || strings.Contains(res.Detail, stale) {
				t.Fatalf("result %+v %v", res, err)
			}
			if tc.reloadErr != nil && !tc.blockNew && strings.Contains(res.Detail, why) != tc.prior {
				t.Fatalf("详情没带上交接失败的原因：%q", res.Detail)
			}
			a := &Agent{Dir: e.upgradeDir(), BinPath: e.bin, BinarySHA256: sha256HexOf(helperOldBin)}
			p := readPreflight(t, a)
			if !tc.prior {
				if p.Backup != "missing" {
					t.Fatalf("没有更早副本时回退后应报 missing，得到 %+v", p)
				}
				return
			}
			if p.Backup != "present" || p.PreviousSHA256 != sha256HexOf(older) {
				t.Fatalf("回退后应放回更早的副本，得到 %+v", p)
			}
			if fi, err := os.Stat(prev); err != nil || !fi.ModTime().Equal(olderAt) {
				t.Fatalf(".prev 修改时间被改动：%v %v", fi, err)
			}
			if _, err := os.Lstat(prev + ".keep"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf(".prev.keep 应已清掉：%v", err)
			}
		})
	}
}

// finish 先删工作区记录、再放回 .prev；在两步之间被打断时，下一次助手启动先把 .prev.keep 放回去。
func TestHelper_SettlesKeepLeftByInterruptedFinish(t *testing.T) {
	e := newHelperEnv(t)
	prev := e.bin + ".prev"
	if err := copyFileSync(e.bin, prev, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prev+".keep", []byte("older-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(prev); err != nil || string(b) != "older-binary" {
		t.Fatalf(".prev %q %v", b, err)
	}
	if _, err := os.Lstat(prev + ".keep"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	// 装成了（.prev 与现装不同）：只删 .keep，不动 .prev
	if err := os.WriteFile(prev+".keep", []byte("stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.helper.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(prev); string(b) != "older-binary" {
		t.Fatalf(".prev %q", b)
	}
	if _, err := os.Lstat(prev + ".keep"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}
