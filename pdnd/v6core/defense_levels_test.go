package v6core

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
)

func withDefenseLevelsProbe(t *testing.T, supported bool) {
	t.Helper()
	oldProbe := defenseLevelsProbe
	defenseLevelsProbe = func(string) bool { return supported }
	t.Cleanup(func() { defenseLevelsProbe = oldProbe })
}

func TestBundleEnabledForEntriesHonorsPerLevelModes(t *testing.T) {
	now := time.Now()
	entries := map[uint64]defrules.Entry{
		1: {Level: defrules.LevelTemp, Deadline: now.Add(time.Minute)},
		2: {Level: defrules.LevelLong, Deadline: now.Add(time.Minute)},
	}
	base := v6DefenseConsumer{hasSettings: true, settings: core.PanelDefenseSettings{Mode: "enforce", Level4: "enforce", Level5: "monitor"}}
	if bundleEnabledForEntries(&base, entries, now, false) {
		t.Fatal("旧子进程不应把 monitor 规则当作 enforce 下发")
	}
	if !bundleEnabledForEntries(&base, entries, now, true) {
		t.Fatal("支持 levels 文件时应下发混合级别规则")
	}
	base.settings.Level4 = "monitor"
	base.settings.Level5 = "enforce"
	if bundleEnabledForEntries(&base, entries, now, false) {
		t.Fatal("旧子进程不应把 L4 monitor 规则当作 enforce 下发")
	}
	base.settings.Level4, base.settings.Level5 = "monitor", "monitor"
	if !bundleEnabledForEntries(&base, entries, now, true) {
		t.Fatal("全 monitor 且支持 levels 文件时应保留规则包")
	}
	base.settings.Mode = "off"
	if bundleEnabledForEntries(&base, entries, now, true) {
		t.Fatal("全 off 不应下发规则包")
	}
}

func TestDefenseLevelsProbeIsCachedAndInjectable(t *testing.T) {
	oldProbe := defenseLevelsProbe
	defer func() { defenseLevelsProbe = oldProbe }()
	bin := "test-defense-levels-cache-" + t.Name()
	calls := 0
	defenseLevelsProbe = func(string) bool { calls++; return true }
	if !supportsDefenseLevels(bin) {
		t.Fatal("expected injected levels probe to report support")
	}
	if !supportsDefenseLevels(bin) {
		t.Fatal("expected cached levels probe to report support")
	}
	if calls != 1 {
		t.Fatalf("probe calls=%d, want 1", calls)
	}
}

func TestPrepareDefenseArgsOffDoesNotWriteBundle(t *testing.T) {
	withDefenseLevelsProbe(t, true)
	e := NewEngine(Options{BinPath: "test-defense-off-" + t.Name(), StateDir: t.TempDir()})
	dir := t.TempDir()
	dm := e.defenseMgr()
	dm.mu.Lock()
	c := dm.getOrCreateLocked("p")
	c.hasSettings = true
	c.settings = core.PanelDefenseSettings{Mode: "off", Level2: "off", Level3: "off", Level4: "off", Level5: "off"}
	c.lastSnapshotEnv = []byte("cached")
	c.chainMinExpiry = time.Now().Add(time.Hour)
	dm.mu.Unlock()
	plan, err := e.prepareDefenseArgs("p", dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.bundleEnabled {
		t.Fatal("off 模式不应启用规则包")
	}
	if _, err := os.Stat(filepath.Join(dir, defenseBundleFilename)); !os.IsNotExist(err) {
		t.Fatalf("off 模式留下 bundle: %v", err)
	}
}

func TestDefenseStatsMixedLevelsCountsOnlyEnforce(t *testing.T) {
	withDefenseLevelsProbe(t, true)
	e := NewEngine(Options{BinPath: "test-defense-stats-" + t.Name(), StateDir: t.TempDir()})
	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{Revision: 1, Mode: "enforce", Level2: "off", Level3: "off", Level4: "enforce", Level5: "monitor"}); err != nil {
		t.Fatal(err)
	}
	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg := signTestBundle(t, pub, priv, keyID, defrules.Bundle{Kind: defrules.Snapshot, Seq: 7, Issued: now, Rules: []defrules.Rule{
		{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: time.Hour, ID: 1},
		{Op: defrules.Deny, Level: defrules.LevelLong, Prefix: netip.MustParsePrefix("203.0.113.0/24"), TTL: time.Hour, ID: 2},
	}})
	res, err := e.ApplyPanelRules("p", pkg)
	if err != nil || res.Rules != 2 {
		t.Fatalf("apply=%#v err=%v", res, err)
	}
	stats := e.DrainDefenseWindow("p", now).Stats
	if stats.RulesActive == 0 || stats.RulesActive >= 2 || stats.AppliedRulesSeq != 7 {
		t.Fatalf("mixed levels stats=%#v", stats)
	}
}

func TestPrepareDefenseArgsWritesMixedLevelsFile(t *testing.T) {
	withDefenseLevelsProbe(t, true)
	e := NewEngine(Options{BinPath: "test-defense-file-" + t.Name(), StateDir: t.TempDir()})
	dir := t.TempDir()
	dm := e.defenseMgr()
	dm.mu.Lock()
	c := dm.getOrCreateLocked("p")
	c.hasSettings = true
	c.settings = core.PanelDefenseSettings{Mode: "enforce", Level4: "enforce", Level5: "monitor"}
	c.lastSnapshotEnv = []byte("cached")
	c.chainMinExpiry = time.Now().Add(time.Hour)
	dm.mu.Unlock()
	plan, err := e.prepareDefenseArgs("p", dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	levels, err := os.ReadFile(filepath.Join(dir, "defense_levels.tab"))
	if err != nil || !strings.Contains(string(levels), "L4=enforce") || !strings.Contains(string(levels), "L5=monitor") {
		t.Fatalf("levels=%q err=%v plan=%#v", levels, err, plan)
	}
}
