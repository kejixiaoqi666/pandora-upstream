package v6core

import (
	"context"
	"fmt"
	"net"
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

func TestV6LiveDefenseLevelsL4EnforceL5Monitor(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("PANDORA_V6_TEST_BIN"))
	if bin == "" {
		t.Skip("未设置 PANDORA_V6_TEST_BIN，跳过真核测试")
	}
	if !WarmupDefenseLevels(bin) {
		t.Skip("当前 PANDORA_V6_TEST_BIN 不支持 --defense-levels-file，跳过分级实测")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	e := NewEngine(Options{BinPath: bin, StateDir: t.TempDir()})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.Start(ctx); err != nil {
		t.Fatalf("start engine: %v", err)
	}
	defer func() { _ = e.Close() }()

	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{
		Revision: 1, Mode: "enforce",
		Level2: "off", Level3: "off", Level4: "enforce", Level5: "monitor",
	}); err != nil {
		t.Fatalf("apply panel defense rev1: %v", err)
	}

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 10320, Issued: now,
		Rules: []defrules.Rule{
			{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.10/32"), TTL: time.Hour, ID: 1},
			{Op: defrules.Deny, Level: defrules.LevelLong, Prefix: netip.MustParsePrefix("203.0.113.10/32"), TTL: time.Hour, ID: 2},
		},
	})
	res, err := e.ApplyPanelRules("p", pkg)
	if err != nil || res.Rules != 2 || res.Seq != 10320 {
		t.Fatalf("apply rules rev1: res=%#v err=%v", res, err)
	}

	cfg := &core.InboundConfig{
		Tag: "socks-live-defense", Protocol: "socks", Listen: "0.0.0.0", Port: port,
	}
	if err := e.ApplyInboundWithUsers(cfg, nil, []core.User{{ID: 1, UUID: "11111111-1111-4111-8111-111111111111"}}); err != nil {
		t.Fatalf("apply inbound: %v", err)
	}

	e.mu.Lock()
	inbDir := e.inbounds[cfg.Tag].dir
	e.mu.Unlock()
	if _, err := os.Stat(filepath.Join(inbDir, defenseBundleFilename)); err != nil {
		t.Fatalf("defense_bundle.pb missing: %v", err)
	}
	levelsRaw, err := os.ReadFile(filepath.Join(inbDir, "defense_levels.tab"))
	if err != nil || !strings.Contains(string(levelsRaw), "L4=enforce") || !strings.Contains(string(levelsRaw), "L5=monitor") {
		t.Fatalf("defense_levels.tab rev1 mismatch: %q err=%v", levelsRaw, err)
	}

	st1 := e.DrainDefenseWindow("p", time.Now()).Stats
	if st1.RulesActive != 1 || st1.AppliedRulesSeq != 10320 {
		t.Fatalf("rev1 stats=%#v, want RulesActive=1 AppliedRulesSeq=10320", st1)
	}

	probeSocksFrom := func(localIP string) (ok bool, canBind bool) {
		dialer := net.Dialer{
			Timeout:   2 * time.Second,
			LocalAddr: &net.TCPAddr{IP: net.ParseIP(localIP)},
		}
		conn, err := dialer.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", port)))
		if err != nil {
			if strings.Contains(err.Error(), "cannot assign requested address") {
				return false, false
			}
			return false, true
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))
		if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
			return false, true
		}
		buf := make([]byte, 2)
		n, err := conn.Read(buf)
		return err == nil && n == 2 && buf[0] == 0x05, true
	}

	if okL4, canBind := probeSocksFrom("198.51.100.10"); canBind {
		if okL4 {
			t.Fatal("L4=enforce 下 198.51.100.10 应被真核拦截，但握手竟放通")
		}
		if okL5, canBindL5 := probeSocksFrom("203.0.113.10"); canBindL5 && !okL5 {
			t.Fatal("L5=monitor 下 203.0.113.10 应放通且仅计数，但被误拦")
		}
		stDrop := e.DrainDefenseWindow("p", time.Now()).Stats
		if stDrop.RuleDrops == 0 || stDrop.WouldRuleDrop == 0 {
			t.Fatalf("L4=enforce+L5=monitor 实包后应同时有 RuleDrops>0 与 WouldRuleDrop>0, got %#v", stDrop)
		}
	}

	// 热切到 L4=monitor + L5=enforce，再推一条 L5 delta，验证真核热更新与统计均一致。
	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{
		Revision: 2, Mode: "enforce",
		Level2: "off", Level3: "off", Level4: "monitor", Level5: "enforce",
	}); err != nil {
		t.Fatalf("apply panel defense rev2: %v", err)
	}
	levelsRaw2, err := os.ReadFile(filepath.Join(inbDir, "defense_levels.tab"))
	if err != nil || !strings.Contains(string(levelsRaw2), "L4=monitor") || !strings.Contains(string(levelsRaw2), "L5=enforce") {
		t.Fatalf("defense_levels.tab rev2 mismatch: %q err=%v", levelsRaw2, err)
	}
	if okL4After, canBind := probeSocksFrom("198.51.100.10"); canBind && !okL4After {
		t.Fatal("热切 L4=monitor 后 198.51.100.10 应放通，但仍被拦截")
	}
	if okL5After, canBindL5 := probeSocksFrom("203.0.113.10"); canBindL5 && okL5After {
		t.Fatal("热切 L5=enforce 后 203.0.113.10 应被拦截，但竟放通")
	}

	delta := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Delta, Seq: 10321, BaseSeq: 10320, Issued: now.Add(time.Second),
		Rules: []defrules.Rule{
			{Op: defrules.Deny, Level: defrules.LevelLong, Prefix: netip.MustParsePrefix("203.0.113.20/32"), TTL: time.Hour, ID: 3},
		},
	})
	res2, err := e.ApplyPanelRules("p", delta)
	if err != nil || res2.Seq != 10321 || res2.Rules != 3 {
		t.Fatalf("apply delta seq=10321: res=%#v err=%v", res2, err)
	}
	stAfter := e.DrainDefenseWindow("p", time.Now()).Stats
	if stAfter.RulesActive != 2 || stAfter.AppliedRulesSeq != 10321 {
		t.Fatalf("rev2 delta stats=%#v, want RulesActive=2 AppliedRulesSeq=10321", stAfter)
	}
}
