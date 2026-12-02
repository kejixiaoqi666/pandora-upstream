package kernel

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/fwhelper"
)

// 状态码是对外契约（上报给面板、后台按码显示）：每一种情形都要走到、且互相区分。
func TestFirewallBridgeStateCodes(t *testing.T) {
	snap := func(h *fwHarness, at time.Time) {
		t.Helper()
		data, _ := json.Marshal(fwhelper.Snapshot{At: at})
		if err := os.WriteFile(h.b.scannersFile, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	status := func(h *fwHarness, ok bool) {
		t.Helper()
		data, _ := json.Marshal(fwhelper.Status{At: h.now, OK: ok, Applied: ok, Seq: 1, Error: map[bool]string{true: "", false: "坏了"}[ok]})
		if err := os.WriteFile(h.b.statusFile, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(h *fwHarness) string {
		t.Helper()
		h.b.tick()
		return FirewallStateNow()
	}

	off := newFWHarness(t)
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.KernelFW = false
	off.setCfg(cfg)
	if got := run(off); got != FWStateOff {
		t.Fatalf("没打开 kernel_fw：%q", got)
	}

	idle := newFWHarness(t)
	idle.setCfg(fwCfg(DefenseOff, DefenseOff))
	if got := run(idle); got != FWStateIdle {
		t.Fatalf("L4、L5 都关：%q", got)
	}

	noSnap := newFWHarness(t)
	noSnap.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	status(noSnap, true)
	if got := run(noSnap); got != FWStateNoSnapshot {
		t.Fatalf("助手还没出过快照：%q", got)
	}

	okH := newFWHarness(t)
	okH.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	status(okH, true)
	snap(okH, okH.now)
	if got := run(okH); got != FWStateOK {
		t.Fatalf("一切正常：%q", got)
	}
	// 快照过期：助手可能没在运行
	okH.now = okH.now.Add(fwSnapshotStale + time.Minute)
	if got := run(okH); got != FWStateNoSnapshot {
		t.Fatalf("快照过期：%q", got)
	}

	bad := newFWHarness(t)
	bad.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	status(bad, false)
	snap(bad, bad.now)
	if got := run(bad); got != FWStateHelperError {
		t.Fatalf("助手应用失败要压过快照正常：%q", got)
	}

	// 规则文件写不了（目录不存在）：优先级最高
	nowrite := newFWHarness(t)
	nowrite.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	nowrite.b.rulesFile = filepath.Join(nowrite.dir, "missing-dir", "rules.json")
	status(nowrite, false)
	if got := run(nowrite); got != FWStateNoHelper {
		t.Fatalf("规则文件写不了：%q", got)
	}

	// 认证来源超过放行名单上限：内核只标记不丢包，要让后台看得见
	trunc := newFWHarness(t)
	trunc.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	for i := 0; i < fwhelper.MaxNeverBlock+10; i++ {
		trunc.good = append(trunc.good, netip.AddrFrom4([4]byte{198, byte(18 + i>>16), byte(i >> 8), byte(i)}))
	}
	status(trunc, true)
	snap(trunc, trunc.now)
	if got := run(trunc); got != FWStateTruncated {
		t.Fatalf("放行名单被截断：%q", got)
	}
}
