package upgrade

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func v6TestKeypair(t *testing.T) (ed25519.PrivateKey, *Keyring) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ring := NewKeyring(pub)
	return priv, ring
}

func v6SignManifest(t *testing.T, priv ed25519.PrivateKey, manifest []byte) []byte {
	t.Helper()
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	sig := ed25519.Sign(priv, manifest)
	raw, err := json.Marshal(SignatureFile{
		KeyID: hex.EncodeToString(sum[:])[:16],
		Sig:   base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func v6SHA256Bytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func v6MakeManifest(t *testing.T, version string, serial uint64, goarch string, mainSHA string, v6 *V6CoreArtifact) []byte {
	t.Helper()
	art := Artifact{
		File:   "pandora-native-linux-" + goarch,
		SHA256: mainSHA,
		V6Core: v6,
	}
	m := Manifest{
		Schema:    1,
		Version:   version,
		Serial:    serial,
		Artifacts: map[string]Artifact{ArchKey(goarch): art},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type drillService struct {
	mu          sync.Mutex
	restarts    int
	onRestart   func(n int) error
}

func (s *drillService) Restart(_ context.Context, _ string) error {
	s.mu.Lock()
	s.restarts++
	n := s.restarts
	fn := s.onRestart
	s.mu.Unlock()
	if fn != nil {
		return fn(n)
	}
	return nil
}

func (s *drillService) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts
}

// loadV6SelfCheckCandidate 仅从环境变量 PANDORA_V6_TEST_BIN 读取真实编译的 rn_server_bin；
// 未设置或文件不可用时跳过真实二进制加载，回退为最小可执行 shell 脚本模拟 --self-check，保证任意环境稳定可跑。
func loadV6SelfCheckCandidate(t *testing.T) ([]byte, bool) {
	t.Helper()
	if p := strings.TrimSpace(os.Getenv("PANDORA_V6_TEST_BIN")); p != "" && runtime.GOARCH == "amd64" {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
				return data, true
			}
		}
	}
	t.Log("PANDORA_V6_TEST_BIN 未设置或不可用，跳过真实 rn_server_bin 加载，改用 --self-check 桩脚本")
	return []byte("#!/bin/sh\n[ \"$1\" = \"--self-check\" ] && exit 0\nexit 2\n"), false
}

func TestParseManifestV6CoreCompatibilityAndValidation(t *testing.T) {
	mainSHA := v6SHA256Bytes([]byte("main-bin"))
	v6SHA := v6SHA256Bytes([]byte("v6-bin"))

	// 1. 旧清单无 v6_core 完全向后兼容
	legacy := v6MakeManifest(t, "v2026.12.1", 100, "amd64", mainSHA, nil)
	m, err := ParseManifest(legacy)
	if err != nil {
		t.Fatalf("legacy manifest rejected: %v", err)
	}
	if m.Artifacts["linux-amd64"].V6Core != nil {
		t.Fatalf("legacy v6_core want nil")
	}

	// 2. 带合法 v6_core 的清单正常解析
	withV6 := v6MakeManifest(t, "v2026.12.2", 101, "amd64", mainSHA, &V6CoreArtifact{
		File:       "rn-server-linux-amd64",
		SHA256:     v6SHA,
		ABIVersion: "v6-abi-1",
	})
	m2, err := ParseManifest(withV6)
	if err != nil {
		t.Fatalf("valid v6_core manifest rejected: %v", err)
	}
	if m2.Artifacts["linux-amd64"].V6Core == nil || m2.Artifacts["linux-amd64"].V6Core.ABIVersion != "v6-abi-1" {
		t.Fatalf("unexpected v6_core: %+v", m2.Artifacts["linux-amd64"].V6Core)
	}

	// 3. 异常 v6_core 字段必须拒收
	badCases := []V6CoreArtifact{
		{File: "../evil", SHA256: v6SHA, ABIVersion: "v6-abi-1"},
		{File: "..", SHA256: v6SHA, ABIVersion: "v6-abi-1"},
		{File: ".", SHA256: v6SHA, ABIVersion: "v6-abi-1"},
		{File: "rn-server-linux-amd64", SHA256: "BADSHA", ABIVersion: "v6-abi-1"},
		{File: "rn-server-linux-amd64", SHA256: v6SHA, ABIVersion: ""},
		{File: "rn-server-linux-amd64", SHA256: v6SHA, ABIVersion: "bad abi"},
	}
	for _, bc := range badCases {
		raw := v6MakeManifest(t, "v2026.12.2", 101, "amd64", mainSHA, &bc)
		if _, err := ParseManifest(raw); err == nil {
			t.Fatalf("invalid v6_core accepted: %+v", bc)
		} else if code, _ := ReasonOf(err, ""); code != ReasonManifestInvalid {
			t.Fatalf("got reason %q want %q", code, ReasonManifestInvalid)
		}
	}
}

// TestV6AutoInstallDrill1NormalUpgradeAndPairedRevert 演练 1：正常双文件签名升级 + 生成双 .prev + 成对退回。
func TestV6AutoInstallDrill1NormalUpgradeAndPairedRevert(t *testing.T) {
	priv, ring := v6TestKeypair(t)
	arch := runtime.GOARCH

	root := t.TempDir()
	stateParent := filepath.Join(root, "state-parent")
	stateDir := filepath.Join(stateParent, StateSubdir)
	workDir := filepath.Join(root, "work")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	oldMain := []byte("old-pandora-native-v1")
	newMain := []byte("new-pandora-native-v2")
	oldV6 := []byte("#!/bin/sh\nexit 0\n# old-v6\n")
	newV6, usedReal := loadV6SelfCheckCandidate(t)
	t.Logf("drill1 real_rn_server_bin=%v size=%d", usedReal, len(newV6))

	binPath := filepath.Join(binDir, "pandora-native")
	v6BinPath := filepath.Join(binDir, "rn_server_bin")
	if err := os.WriteFile(binPath, oldMain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v6BinPath, oldV6, 0o755); err != nil {
		t.Fatal(err)
	}

	mainFile := "pandora-native-linux-" + arch
	v6File := "rn-server-linux-" + arch
	manifest := v6MakeManifest(t, "v2026.12.200", 200, arch, v6SHA256Bytes(newMain), &V6CoreArtifact{
		File:       v6File,
		SHA256:     v6SHA256Bytes(newV6),
		ABIVersion: "v6-abi-1",
	})
	sig := v6SignManifest(t, priv, manifest)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/" + mainFile:
			_, _ = w.Write(newMain)
		case "/dist/" + v6File:
			_, _ = w.Write(newV6)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	agent := &Agent{
		Dir:          stateDir,
		Keyring:      ring,
		BuildSerial:  100,
		GOARCH:       arch,
		BinarySHA256: v6SHA256Bytes(oldMain),
		Transport:    srv.Client().Transport,
		BinPath:      binPath,
	}
	if err := agent.Stage(context.Background(), StageRequest{
		JobID:            "drill1-job-1",
		Manifest:         manifest,
		Signature:        sig,
		BinaryURL:        srv.URL + "/dist/" + mainFile + "?token=secret-dont-leak",
		ConfirmWithinSec: 30,
	}); err != nil {
		t.Fatalf("Stage failed: %v", err)
	}

	svc := &drillService{}
	svc.onRestart = func(int) error {
		// 模拟新进程启动并连上面板后写出 healthy 标记
		newAgent := &Agent{Dir: stateDir, BinarySHA256: v6SHA256Bytes(newMain)}
		ok, err := newAgent.MarkHealthy()
		if err != nil || !ok {
			t.Errorf("MarkHealthy ok=%v err=%v", ok, err)
		}
		return nil
	}

	now := time.Unix(1700000000, 0)
	h := &Helper{
		StateParent:  stateParent,
		WorkDir:      workDir,
		BinPath:      binPath,
		V6BinPath:    v6BinPath,
		Keyring:      ring,
		BuildSerial:  100,
		GOARCH:       arch,
		Service:      svc,
		Now:          func() time.Time { return now },
		Sleep:        func(context.Context, time.Duration) error { now = now.Add(time.Second); return nil },
		PollInterval: time.Millisecond,
	}
	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("Helper.Run failed: %v", err)
	}
	if svc.count() != 1 {
		t.Fatalf("restarts=%d want 1", svc.count())
	}
	if got, _ := sha256File(binPath); got != v6SHA256Bytes(newMain) {
		t.Fatalf("main bin not updated: got=%s", got)
	}
	if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(newV6) {
		t.Fatalf("v6 bin not updated: got=%s", got)
	}
	if got, _ := sha256File(binPath + ".prev"); got != v6SHA256Bytes(oldMain) {
		t.Fatalf("main .prev mismatch: got=%s", got)
	}
	if got, _ := sha256File(v6BinPath + ".prev"); got != v6SHA256Bytes(oldV6) {
		t.Fatalf("v6 .prev mismatch: got=%s", got)
	}
	if _, err := os.Lstat(filepath.Join(workDir, FileApplying)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("work applying should be cleaned: %v", err)
	}

	// 验证成对 Revert：同时把 pandora-native 和 rn_server_bin 退回旧版
	revAgent := &Agent{
		Dir:          stateDir,
		BinPath:      binPath,
		BinarySHA256: v6SHA256Bytes(newMain),
		Now:          func() time.Time { return time.Now() },
	}
	if err := revAgent.Revert(context.Background(), "drill1-revert-1", 30); err != nil {
		t.Fatalf("Revert stage failed: %v", err)
	}
	svc.onRestart = func(int) error {
		oldA := &Agent{Dir: stateDir, BinarySHA256: v6SHA256Bytes(oldMain)}
		_, _ = oldA.MarkHealthy()
		return nil
	}
	h.Now = time.Now
	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("Helper.Run revert failed: %v", err)
	}
	if got, _ := sha256File(binPath); got != v6SHA256Bytes(oldMain) {
		t.Fatalf("reverted main mismatch: %s", got)
	}
	if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(oldV6) {
		t.Fatalf("reverted v6 mismatch: %s", got)
	}
}

// TestV6AutoInstallDrill2RejectBadSigBadSHAAndBadSelfCheck 演练 2：坏签名 / 坏 V6 SHA / --self-check 非 0 全部在暂存阶段拒收，且助手侧独立复核兜底。
func TestV6AutoInstallDrill2RejectBadSigBadSHAAndBadSelfCheck(t *testing.T) {
	priv, ring := v6TestKeypair(t)
	arch := runtime.GOARCH
	mainBin := []byte("main-v2")
	badSelfCheckV6 := []byte("#!/bin/sh\necho 'broken abi' >&2\nexit 17\n")
	goodV6 := []byte("#!/bin/sh\n[ \"$1\" = \"--self-check\" ] && exit 0\nexit 1\n")

	t.Run("bad_signature", func(t *testing.T) {
		root := t.TempDir()
		stateDir := filepath.Join(root, "state", StateSubdir)
		manifest := v6MakeManifest(t, "v2", 200, arch, v6SHA256Bytes(mainBin), &V6CoreArtifact{
			File: "rn-server-linux-" + arch, SHA256: v6SHA256Bytes(goodV6), ABIVersion: "v6-abi-1",
		})
		badSig := v6SignManifest(t, priv, []byte("tampered"))
		agent := &Agent{Dir: stateDir, Keyring: ring, BuildSerial: 100, GOARCH: arch, AllowHTTP: true}
		err := agent.Stage(context.Background(), StageRequest{
			JobID: "drill2-badsig", Manifest: manifest, Signature: badSig, BinaryURL: "http://127.0.0.1/pandora-native",
		})
		if code, _ := ReasonOf(err, ""); code != ReasonSignatureInvalid {
			t.Fatalf("got err=%v code=%q want %q", err, code, ReasonSignatureInvalid)
		}
		if _, err := os.Lstat(filepath.Join(stateDir, FileRequest)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("request must not be written")
		}
	})

	t.Run("bad_v6_sha256", func(t *testing.T) {
		root := t.TempDir()
		stateDir := filepath.Join(root, "state", StateSubdir)
		mainFile := "pandora-native-linux-" + arch
		v6File := "rn-server-linux-" + arch
		manifest := v6MakeManifest(t, "v2", 200, arch, v6SHA256Bytes(mainBin), &V6CoreArtifact{
			File: v6File, SHA256: v6SHA256Bytes(goodV6), ABIVersion: "v6-abi-1",
		})
		sig := v6SignManifest(t, priv, manifest)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, v6File) {
				_, _ = w.Write([]byte("corrupted-v6-bytes"))
				return
			}
			_, _ = w.Write(mainBin)
		}))
		defer srv.Close()

		agent := &Agent{Dir: stateDir, Keyring: ring, BuildSerial: 100, GOARCH: arch, Transport: srv.Client().Transport}
		err := agent.Stage(context.Background(), StageRequest{
			JobID: "drill2-badsha", Manifest: manifest, Signature: sig, BinaryURL: srv.URL + "/dist/" + mainFile,
		})
		if code, _ := ReasonOf(err, ""); code != ReasonSHA256Mismatch {
			t.Fatalf("got err=%v code=%q want %q", err, code, ReasonSHA256Mismatch)
		}
		if _, err := os.Lstat(filepath.Join(stateDir, FileRequest)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("request must not be written")
		}
		if _, err := os.Lstat(filepath.Join(stateDir, FileV6Next)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("v6_next must be cleaned")
		}
	})

	t.Run("v6_self_check_nonzero_rejected", func(t *testing.T) {
		root := t.TempDir()
		stateDir := filepath.Join(root, "state", StateSubdir)
		mainFile := "pandora-native-linux-" + arch
		v6File := "rn-server-linux-" + arch
		manifest := v6MakeManifest(t, "v2", 200, arch, v6SHA256Bytes(mainBin), &V6CoreArtifact{
			File: v6File, SHA256: v6SHA256Bytes(badSelfCheckV6), ABIVersion: "v6-abi-1",
		})
		sig := v6SignManifest(t, priv, manifest)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, v6File) {
				_, _ = w.Write(badSelfCheckV6)
				return
			}
			_, _ = w.Write(mainBin)
		}))
		defer srv.Close()

		agent := &Agent{Dir: stateDir, Keyring: ring, BuildSerial: 100, GOARCH: arch, Transport: srv.Client().Transport}
		err := agent.Stage(context.Background(), StageRequest{
			JobID: "drill2-selfcheck", Manifest: manifest, Signature: sig, BinaryURL: srv.URL + "/dist/" + mainFile,
		})
		if code, detail := ReasonOf(err, ""); code != ReasonApplyFailed || !strings.Contains(detail, "自检失败") {
			t.Fatalf("got err=%v code=%q detail=%q", err, code, detail)
		}
		for _, f := range []string{FileRequest, FileNext, FileV6Next, FileV6NextTmp} {
			if _, err := os.Lstat(filepath.Join(stateDir, f)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("staging artifact %s leaked", f)
			}
		}
	})

	t.Run("helper_rejects_tampered_v6_next", func(t *testing.T) {
		root := t.TempDir()
		stateParent := filepath.Join(root, "state-parent")
		stateDir := filepath.Join(stateParent, StateSubdir)
		workDir := filepath.Join(root, "work")
		binDir := filepath.Join(root, "bin")
		_ = os.MkdirAll(stateDir, 0o700)
		_ = os.MkdirAll(binDir, 0o755)

		oldMain := []byte("old-main")
		oldV6 := []byte("old-v6")
		binPath := filepath.Join(binDir, "pandora-native")
		v6BinPath := filepath.Join(binDir, "rn_server_bin")
		_ = os.WriteFile(binPath, oldMain, 0o755)
		_ = os.WriteFile(v6BinPath, oldV6, 0o755)

		manifest := v6MakeManifest(t, "v2", 200, arch, v6SHA256Bytes(mainBin), &V6CoreArtifact{
			File: "rn-server-linux-" + arch, SHA256: v6SHA256Bytes(goodV6), ABIVersion: "v6-abi-1",
		})
		sig := v6SignManifest(t, priv, manifest)
		reqBody, _ := json.Marshal(Request{JobID: "drill2-tamper", ConfirmWithinSec: 30})
		_ = os.WriteFile(filepath.Join(stateDir, FileNext), mainBin, 0o600)
		_ = os.WriteFile(filepath.Join(stateDir, FileV6Next), []byte("tampered-after-stage"), 0o600)
		_ = os.WriteFile(filepath.Join(stateDir, FileManifest), manifest, 0o644)
		_ = os.WriteFile(filepath.Join(stateDir, FileSignature), sig, 0o644)
		_ = os.WriteFile(filepath.Join(stateDir, FileRequest), reqBody, 0o644)

		svc := &drillService{}
		h := &Helper{
			StateParent: stateParent, WorkDir: workDir, BinPath: binPath, V6BinPath: v6BinPath,
			Keyring: ring, BuildSerial: 100, GOARCH: arch, Service: svc,
		}
		if err := h.Run(context.Background()); err != nil {
			t.Fatalf("Helper.Run: %v", err)
		}
		if svc.count() != 0 {
			t.Fatalf("service must not restart on tampered v6_next")
		}
		if got, _ := sha256File(binPath); got != v6SHA256Bytes(oldMain) {
			t.Fatalf("main mutated on tampered v6_next")
		}
		if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(oldV6) {
			t.Fatalf("v6 mutated on tampered v6_next")
		}
		res, err := (&Agent{Dir: stateDir}).Result()
		if err != nil || res == nil || res.ReasonCode != ReasonSHA256Mismatch {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
	})
}

// TestV6AutoInstallDrill3PairedRollbackAndApplyingResume 演练 3：确认超时成对回滚、首次安装无旧 V6 清理、applying 断电续做。
func TestV6AutoInstallDrill3PairedRollbackAndApplyingResume(t *testing.T) {
	priv, ring := v6TestKeypair(t)
	arch := runtime.GOARCH
	oldMain := []byte("old-main-v1")
	newMain := []byte("new-main-v2")
	oldV6 := []byte("#!/bin/sh\nexit 0\n# old-v6\n")
	newV6 := []byte("#!/bin/sh\n[ \"$1\" = \"--self-check\" ] && exit 0\nexit 1\n")

	runConfirmTimeout := func(t *testing.T, preExistingV6 bool) {
		t.Helper()
		root := t.TempDir()
		stateParent := filepath.Join(root, "state-parent")
		stateDir := filepath.Join(stateParent, StateSubdir)
		workDir := filepath.Join(root, "work")
		binDir := filepath.Join(root, "bin")
		_ = os.MkdirAll(binDir, 0o755)

		binPath := filepath.Join(binDir, "pandora-native")
		v6BinPath := filepath.Join(binDir, "rn_server_bin")
		_ = os.WriteFile(binPath, oldMain, 0o755)
		if preExistingV6 {
			_ = os.WriteFile(v6BinPath, oldV6, 0o755)
		}

		mainFile := "pandora-native-linux-" + arch
		v6File := "rn-server-linux-" + arch
		manifest := v6MakeManifest(t, "v2026.12.201", 201, arch, v6SHA256Bytes(newMain), &V6CoreArtifact{
			File: v6File, SHA256: v6SHA256Bytes(newV6), ABIVersion: "v6-abi-1",
		})
		sig := v6SignManifest(t, priv, manifest)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, v6File) {
				_, _ = w.Write(newV6)
				return
			}
			_, _ = w.Write(newMain)
		}))
		defer srv.Close()

		agent := &Agent{Dir: stateDir, Keyring: ring, BuildSerial: 100, GOARCH: arch, Transport: srv.Client().Transport}
		if err := agent.Stage(context.Background(), StageRequest{
			JobID: "drill3-timeout", Manifest: manifest, Signature: sig, BinaryURL: srv.URL + "/dist/" + mainFile, ConfirmWithinSec: 30,
		}); err != nil {
			t.Fatalf("Stage: %v", err)
		}

		now := time.Unix(1700000000, 0)
		svc := &drillService{}
		h := &Helper{
			StateParent: stateParent, WorkDir: workDir, BinPath: binPath, V6BinPath: v6BinPath,
			Keyring: ring, BuildSerial: 100, GOARCH: arch, Service: svc,
			Now:          func() time.Time { return now },
			Sleep:        func(context.Context, time.Duration) error { now = now.Add(10 * time.Second); return nil },
			PollInterval: time.Millisecond,
		}
		if err := h.Run(context.Background()); err != nil {
			t.Fatalf("Helper.Run: %v", err)
		}
		if svc.count() != 2 {
			t.Fatalf("restarts=%d want 2 (upgrade + rollback)", svc.count())
		}
		if got, _ := sha256File(binPath); got != v6SHA256Bytes(oldMain) {
			t.Fatalf("main not rolled back: %s", got)
		}
		if preExistingV6 {
			if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(oldV6) {
				t.Fatalf("v6 not rolled back to old version: %s", got)
			}
		} else {
			if _, err := os.Lstat(v6BinPath); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("first-time v6 bin should be removed on rollback, got err=%v", err)
			}
		}
		res, err := agent.Result()
		if err != nil || res == nil || res.Phase != PhaseRolledBack || res.ReasonCode != ReasonConfirmTimeout {
			t.Fatalf("unexpected result: %+v err=%v", res, err)
		}
	}

	t.Run("confirm_timeout_restores_existing_v6", func(t *testing.T) { runConfirmTimeout(t, true) })
	t.Run("confirm_timeout_removes_first_time_v6", func(t *testing.T) { runConfirmTimeout(t, false) })

	t.Run("applying_resume_after_crash_between_renames_rolls_back_pair", func(t *testing.T) {
		root := t.TempDir()
		stateParent := filepath.Join(root, "state-parent")
		stateDir := filepath.Join(stateParent, StateSubdir)
		workDir := filepath.Join(root, "work")
		binDir := filepath.Join(root, "bin")
		_ = os.MkdirAll(stateDir, 0o700)
		_ = os.MkdirAll(workDir, 0o700)
		_ = os.MkdirAll(binDir, 0o755)

		binPath := filepath.Join(binDir, "pandora-native")
		v6BinPath := filepath.Join(binDir, "rn_server_bin")
		// 模拟主程序已换成新版、V6 内核还留在旧版且 .new 丢失的断电残态
		_ = os.WriteFile(binPath, newMain, 0o755)
		_ = os.WriteFile(binPath+".prev", oldMain, 0o755)
		_ = os.WriteFile(v6BinPath, newV6, 0o755)
		_ = os.WriteFile(v6BinPath+".prev", oldV6, 0o755)

		rec := workRecord{
			JobID:            "drill3-resume-1",
			TargetSHA256:     v6SHA256Bytes(newMain),
			PrevSHA256:       v6SHA256Bytes(oldMain),
			ConfirmWithinSec: 30,
			StartedAt:        1700000000,
			Stage:            stageRollingBack,
			V6TargetSHA256:   v6SHA256Bytes(newV6),
			V6PrevSHA256:     v6SHA256Bytes(oldV6),
			V6PrevExisted:    true,
			ResultPhase:      PhaseRolledBack,
			ResultCode:       ReasonConfirmTimeout,
			ResultDetail:     "断电后继续成对回退",
		}
		raw, _ := json.Marshal(rec)
		_ = os.WriteFile(filepath.Join(workDir, FileApplying), raw, 0o600)

		svc := &drillService{}
		h := &Helper{
			StateParent: stateParent, WorkDir: workDir, BinPath: binPath, V6BinPath: v6BinPath,
			Keyring: ring, BuildSerial: 100, GOARCH: arch, Service: svc,
		}
		if err := h.Run(context.Background()); err != nil {
			t.Fatalf("Helper.Run resume: %v", err)
		}
		if got, _ := sha256File(binPath); got != v6SHA256Bytes(oldMain) {
			t.Fatalf("resume main not rolled back: %s", got)
		}
		if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(oldV6) {
			t.Fatalf("resume v6 not rolled back: %s", got)
		}
		if _, err := os.Lstat(filepath.Join(workDir, FileApplying)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("work applying should be cleaned after resume rollback")
		}
	})
}

// TestV6LegacyManifestDoesNotTouchExistingV6Bin 验证 manifest 不含 v6_core 时，
// 升级助手绝不触碰、修改、备份或删除现有 rn_server_bin。
func TestV6LegacyManifestDoesNotTouchExistingV6Bin(t *testing.T) {
	priv, ring := v6TestKeypair(t)
	arch := runtime.GOARCH
	root := t.TempDir()
	stateParent, workDir, binDir := filepath.Join(root, "state-parent"), filepath.Join(root, "work"), filepath.Join(root, "bin")
	stateDir := filepath.Join(stateParent, StateSubdir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldMain, newMain := []byte("old-main-legacy"), []byte("new-main-legacy")
	existingV6 := []byte("#!/bin/sh\nexit 0\n# untouched-v6\n")
	binPath, v6BinPath := filepath.Join(binDir, "pandora-native"), filepath.Join(binDir, "rn_server_bin")
	if err := os.WriteFile(binPath, oldMain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v6BinPath, existingV6, 0o755); err != nil {
		t.Fatal(err)
	}
	origMod := time.Unix(1699900000, 0)
	if err := os.Chtimes(v6BinPath, origMod, origMod); err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Lstat(v6BinPath)
	if err != nil {
		t.Fatal(err)
	}
	mainFile := "pandora-native-linux-" + arch
	manifest := v6MakeManifest(t, "v2026.12.300", 300, arch, v6SHA256Bytes(newMain), nil)
	if strings.Contains(string(manifest), `"v6_core"`) {
		t.Fatalf("legacy manifest 不应包含 v6_core: %s", manifest)
	}
	var v6DownloadAttempted bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "rn-server-") {
			v6DownloadAttempted = true
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/dist/"+mainFile {
			_, _ = w.Write(newMain)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	agent := &Agent{Dir: stateDir, Keyring: ring, BuildSerial: 100, GOARCH: arch, BinarySHA256: v6SHA256Bytes(oldMain), Transport: srv.Client().Transport, BinPath: binPath}
	if err := agent.Stage(context.Background(), StageRequest{JobID: "legacy-no-v6-1", Manifest: manifest, Signature: v6SignManifest(t, priv, manifest), BinaryURL: srv.URL + "/dist/" + mainFile, ConfirmWithinSec: 30}); err != nil {
		t.Fatalf("Stage 失败: %v", err)
	}
	svc := &drillService{onRestart: func(int) error {
		if ok, err := (&Agent{Dir: stateDir, BinarySHA256: v6SHA256Bytes(newMain)}).MarkHealthy(); err != nil || !ok {
			t.Errorf("MarkHealthy ok=%v err=%v", ok, err)
		}
		return nil
	}}
	now := time.Unix(1700000000, 0)
	h := &Helper{StateParent: stateParent, WorkDir: workDir, BinPath: binPath, V6BinPath: v6BinPath, Keyring: ring, BuildSerial: 100, GOARCH: arch, Service: svc, Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) error { now = now.Add(time.Second); return nil }, PollInterval: time.Millisecond}
	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("Helper.Run 失败: %v", err)
	}
	if v6DownloadAttempted {
		t.Fatal("不含 v6_core 的 manifest 不应尝试下载 rn-server 工件")
	}
	if got, _ := sha256File(binPath); got != v6SHA256Bytes(newMain) {
		t.Fatalf("主程序未升级: got=%s", got)
	}
	if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(existingV6) {
		t.Fatalf("现有 rn_server_bin 被改动: got=%s", got)
	}
	if afterInfo, err := os.Lstat(v6BinPath); err != nil || !afterInfo.ModTime().Equal(origInfo.ModTime()) {
		t.Fatalf("现有 rn_server_bin 状态或 mtime 被改动: info=%v err=%v want=%v", afterInfo, err, origInfo.ModTime())
	}
	for _, extra := range []string{v6BinPath + ".prev", v6BinPath + ".new", v6BinPath + ".prev.keep"} {
		if _, err := os.Lstat(extra); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("不含 v6_core 时不应产生伴生文件 %s: %v", extra, err)
		}
	}
}

// TestV6HelperRevertBoundaries 覆盖 helper_revert 与 V6 伴生内核相关的全部边界：
// 48 小时窗口内成对退回、超过 48 小时不退回、摘要相同不退回、缺 .prev 仅退回主程序。
func TestV6HelperRevertBoundaries(t *testing.T) {
	oldMain, newMain := []byte("old-main-revert"), []byte("new-main-revert")
	oldV6, newV6 := []byte("#!/bin/sh\nexit 0\n# old-v6-revert\n"), []byte("#!/bin/sh\nexit 0\n# new-v6-revert\n")
	cases := []struct {
		name         string
		mainAge      time.Duration
		v6Age        time.Duration
		hasV6Prev    bool
		sameMain     bool
		sameV6       bool
		wantRestarts int
		wantMain     []byte
		wantV6       []byte
		wantErrPart  string
	}{
		{"within_48h_paired_revert", RevertWindow - time.Minute, RevertWindow - time.Minute, true, false, false, 1, oldMain, oldV6, ""},
		{"main_prev_over_48h_rejected", RevertWindow + time.Minute, time.Hour, true, false, false, 0, newMain, newV6, "48 小时"},
		{"v6_prev_over_48h_reverts_main_only", time.Hour, RevertWindow + time.Minute, true, false, false, 1, oldMain, newV6, ""},
		{"main_prev_same_sha_rejected", time.Hour, time.Hour, true, true, false, 0, newMain, newV6, "同一版"},
		{"v6_prev_same_sha_reverts_main_only", time.Hour, time.Hour, true, false, true, 1, oldMain, newV6, ""},
		{"missing_v6_prev_reverts_main_only", time.Hour, time.Hour, false, false, false, 1, oldMain, newV6, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stateParent, workDir, binDir := filepath.Join(root, "state-parent"), filepath.Join(root, "work"), filepath.Join(root, "bin")
			stateDir := filepath.Join(stateParent, StateSubdir)
			_ = os.MkdirAll(stateDir, 0o700)
			_ = os.MkdirAll(binDir, 0o755)
			binPath, v6BinPath := filepath.Join(binDir, "pandora-native"), filepath.Join(binDir, "rn_server_bin")
			baseNow := time.Now().Truncate(time.Second)
			mainPrev := oldMain
			if tc.sameMain {
				mainPrev = newMain
			}
			_ = os.WriteFile(binPath, newMain, 0o755)
			_ = os.WriteFile(v6BinPath, newV6, 0o755)
			_ = os.WriteFile(binPath+".prev", mainPrev, 0o755)
			mp := baseNow.Add(-tc.mainAge)
			_ = os.Chtimes(binPath+".prev", mp, mp)
			if tc.hasV6Prev {
				v6Prev := oldV6
				if tc.sameV6 {
					v6Prev = newV6
				}
				_ = os.WriteFile(v6BinPath+".prev", v6Prev, 0o755)
				vp := baseNow.Add(-tc.v6Age)
				_ = os.Chtimes(v6BinPath+".prev", vp, vp)
			}
			raw, _ := json.Marshal(Request{JobID: "rev-" + strings.ReplaceAll(tc.name, "_", "-"), Revert: true, ConfirmWithinSec: 30})
			if err := os.WriteFile(filepath.Join(stateDir, FileRequest), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			svc := &drillService{}
			if tc.wantErrPart == "" {
				svc.onRestart = func(int) error {
					_, _ = (&Agent{Dir: stateDir, BinarySHA256: v6SHA256Bytes(oldMain)}).MarkHealthy()
					return nil
				}
			}
			now := baseNow
			_, ring := v6TestKeypair(t)
			h := &Helper{StateParent: stateParent, WorkDir: workDir, BinPath: binPath, V6BinPath: v6BinPath, Keyring: ring, BuildSerial: 100, GOARCH: runtime.GOARCH, Service: svc, Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) error { now = now.Add(time.Second); return nil }, PollInterval: time.Millisecond}
			if err := h.Run(context.Background()); err != nil {
				t.Fatalf("Helper.Run 失败: %v", err)
			}
			if svc.count() != tc.wantRestarts {
				t.Fatalf("restarts=%d want %d", svc.count(), tc.wantRestarts)
			}
			if got, _ := sha256File(binPath); got != v6SHA256Bytes(tc.wantMain) {
				t.Fatalf("主程序摘要不符: got=%s", got)
			}
			if got, _ := sha256File(v6BinPath); got != v6SHA256Bytes(tc.wantV6) {
				t.Fatalf("V6 内核摘要不符: got=%s", got)
			}
			if tc.wantErrPart != "" {
				res, err := (&Agent{Dir: stateDir}).Result()
				if err != nil || res == nil || res.Phase != PhaseFailed || !strings.Contains(res.Detail, tc.wantErrPart) {
					t.Fatalf("result=%+v err=%v want 包含 %q", res, err, tc.wantErrPart)
				}
			}
			if !tc.hasV6Prev {
				if _, err := os.Lstat(v6BinPath + ".prev"); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("缺 V6 .prev 时不应凭空创建 V6 .prev: %v", err)
				}
			}
		})
	}
}
