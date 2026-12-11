package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newRevertAgent：装着 "new-binary"，.prev 是一小时前写的 "old-binary"，时钟固定。
func newRevertAgent(t *testing.T) (*Agent, time.Time) {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	binDir := t.TempDir()
	a := &Agent{
		Dir:          t.TempDir(),
		BinPath:      filepath.Join(binDir, "pandora-native"),
		BinarySHA256: sha256HexOf(helperNewBin),
		Now:          func() time.Time { return now },
	}
	writeAgentPrev(t, a, helperOldBin, now.Add(-time.Hour))
	return a, now
}

func writeAgentPrev(t *testing.T, a *Agent, content string, mod time.Time) {
	t.Helper()
	prev := a.BinPath + ".prev"
	if err := os.WriteFile(prev, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(prev, mod, mod); err != nil {
		t.Fatal(err)
	}
}

const revertJobID = "550e8400-e29b-41d4-a716-446655440000"

func TestAgentRevertWritesRequest(t *testing.T) {
	a, _ := newRevertAgent(t)
	// 上一次暂存留下的件要清掉，助手看到的只有 revert 请求
	for _, name := range []string{FileNext, FileManifest, FileSignature} {
		if err := os.WriteFile(filepath.Join(a.Dir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Revert(context.Background(), revertJobID, 120); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.Dir, FileRequest))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["job_id"] != revertJobID || got["confirm_within_sec"] != float64(120) || got["revert"] != true {
		t.Fatalf("request = %s", raw)
	}
	for _, name := range []string{FileNext, FileManifest, FileSignature} {
		if _, err := os.Lstat(filepath.Join(a.Dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("暂存件 %s 应删掉：%v", name, err)
		}
	}
}

func TestAgentRevertBusy(t *testing.T) {
	for _, name := range []string{FileRequest, FileApplying} {
		t.Run(name, func(t *testing.T) {
			a, _ := newRevertAgent(t)
			old := []byte(`{"job_id":"old","sha256":"x"}`)
			if err := os.WriteFile(filepath.Join(a.Dir, name), old, 0o644); err != nil {
				t.Fatal(err)
			}
			err := a.Revert(context.Background(), revertJobID, 120)
			if code, _ := ReasonOf(err, ""); code != ReasonBusy {
				t.Fatalf("code=%q err=%v", code, err)
			}
			if got, _ := os.ReadFile(filepath.Join(a.Dir, name)); string(got) != string(old) {
				t.Fatalf("%s 被改了：%s", name, got)
			}
			if name == FileApplying {
				if _, err := os.Lstat(filepath.Join(a.Dir, FileRequest)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("busy 时不应写 request")
				}
			}
		})
	}
}

func TestAgentRevertPrecheckRejects(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, a *Agent, now time.Time)
	}{
		{"没有 .prev", func(t *testing.T, a *Agent, _ time.Time) { _ = os.Remove(a.BinPath + ".prev") }},
		{"超过 48 小时", func(t *testing.T, a *Agent, now time.Time) {
			writeAgentPrev(t, a, helperOldBin, now.Add(-RevertWindow-time.Minute))
		}},
		{"修改时间在未来", func(t *testing.T, a *Agent, now time.Time) {
			writeAgentPrev(t, a, helperOldBin, now.Add(10*time.Minute))
		}},
		{"与现在相同", func(t *testing.T, a *Agent, now time.Time) {
			writeAgentPrev(t, a, helperNewBin, now.Add(-time.Hour))
		}},
		{"任务 id 不合规", func(t *testing.T, a *Agent, _ time.Time) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, now := newRevertAgent(t)
			tc.setup(t, a, now)
			jobID := revertJobID
			if tc.name == "任务 id 不合规" {
				jobID = "../x"
			}
			err := a.Revert(context.Background(), jobID, 120)
			if code, _ := ReasonOf(err, ""); code != ReasonApplyFailed {
				t.Fatalf("code=%q err=%v", code, err)
			}
			if _, err := os.Lstat(filepath.Join(a.Dir, FileRequest)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("预检不过不应写 request")
			}
		})
	}

	// 窗口边上：47 小时前的 .prev 能退
	a, now := newRevertAgent(t)
	writeAgentPrev(t, a, helperOldBin, now.Add(-47*time.Hour))
	if err := a.Revert(context.Background(), revertJobID, 120); err != nil {
		t.Fatalf("47 小时内应放行：%v", err)
	}
}
