package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// netTuneRoot 造一份最小的 /proc/sys 树，cc 为当前拥塞算法。
func netTuneRoot(t *testing.T, cc string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"proc/sys/net/ipv4/tcp_congestion_control":           cc,
		"proc/sys/net/ipv4/tcp_available_congestion_control": "reno cubic bbr",
		"proc/sys/net/core/default_qdisc":                    "pfifo_fast",
		"proc/sys/net/core/rmem_max":                         "212992",
		"proc/meminfo":                                       "MemTotal: 8388608 kB",
	}
	for rel, v := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestNetTuneCheckDoesNotChange(t *testing.T) {
	root := netTuneRoot(t, "cubic")
	var out bytes.Buffer
	if err := netTuneCommand([]string{"--check"}, func() int { return 1000 }, &out, root, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "将调整") {
		t.Fatalf("--check 应打印方案：%s", out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "proc/sys/net/ipv4/tcp_congestion_control")); strings.TrimSpace(string(b)) != "cubic" {
		t.Fatal("--check 不该改参数")
	}
}

func TestNetTuneSkipsWhenBBROn(t *testing.T) {
	root := netTuneRoot(t, "bbr")
	var out bytes.Buffer
	if err := netTuneCommand(nil, func() int { return 0 }, &out, root, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "跳过") {
		t.Fatalf("已开 BBR 应跳过：%s", out.String())
	}
}

func TestNetTuneNeedsRootToApply(t *testing.T) {
	if err := netTuneCommand(nil, func() int { return 1000 }, &bytes.Buffer{}, netTuneRoot(t, "cubic"), nil); err == nil {
		t.Fatal("非 root 应用应报错")
	}
	if err := netRestoreCommand(nil, func() int { return 1000 }, &bytes.Buffer{}, t.TempDir()); err == nil {
		t.Fatal("非 root 还原应报错")
	}
}
