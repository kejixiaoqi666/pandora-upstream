package service

// 收敛接线里不连库的两样：读 cgroup 内存（MemBusy）与旧轮次互斥（BlockedBy）。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadCgroupMemory(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "cgroup")
	sys := filepath.Join(root, "sys")
	dir := filepath.Join(sys, "system.slice", "pandora-serve.service")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok := readCgroupMemory(proc, sys); ok {
		t.Fatal("没有 /proc/self/cgroup 时应读不出")
	}
	// 只有 v1 的行：不认
	write(proc, "12:memory:/system.slice/pandora-serve.service\n")
	if _, _, ok := readCgroupMemory(proc, sys); ok {
		t.Fatal("没有 0:: 行时应读不出")
	}
	write(proc, "0::/system.slice/pandora-serve.service\n")
	if _, _, ok := readCgroupMemory(proc, sys); ok {
		t.Fatal("没有 memory.current 时应读不出")
	}
	write(filepath.Join(dir, "memory.current"), "322122547\n")
	write(filepath.Join(dir, "memory.max"), "max\n")
	if _, _, ok := readCgroupMemory(proc, sys); ok {
		t.Fatal("上限是 max（没有上限）时应读不出")
	}
	write(filepath.Join(dir, "memory.max"), "536870912\n")
	current, limit, ok := readCgroupMemory(proc, sys)
	if !ok || current != 322122547 || limit != 536870912 {
		t.Fatalf("读到 %d / %d ok=%v", current, limit, ok)
	}
}

func TestRolloutMemBusy(t *testing.T) {
	s := &Service{}
	for _, c := range []struct {
		current, limit uint64
		ok, want       bool
	}{
		{599, 1000, true, false},
		{600, 1000, true, true},
		{1000, 1000, true, true},
		{900, 1000, false, false}, // 读不出
		{900, 0, true, false},     // 没有上限
	} {
		s.rollout.memUsage = func() (uint64, uint64, bool) { return c.current, c.limit, c.ok }
		if got := s.rolloutMemBusy(); got != c.want {
			t.Errorf("用量 %d / %d ok=%v：得 %v，应 %v", c.current, c.limit, c.ok, got, c.want)
		}
	}
}

func TestRolloutBlockedBy(t *testing.T) {
	s := &Service{}
	s.rollout.roundEnv = filepath.Join(t.TempDir(), "round.env")
	if got := s.rolloutBlockedBy(); got != "" {
		t.Fatalf("状态文件不在时不该挡：%q", got)
	}
	if err := os.WriteFile(s.rollout.roundEnv, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.rolloutBlockedBy(); got != rolloutBlockedOldRound {
		t.Fatalf("状态文件在时应挡：%q", got)
	}
}
