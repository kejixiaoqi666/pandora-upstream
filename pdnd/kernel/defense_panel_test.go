package kernel

import (
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// 面板开关的合并规则（defense_panel.go）：测试结束后清掉面板设置并还原本机配置，不污染别的用例。
func resetPanelDefense(t *testing.T, consumers ...string) {
	t.Helper()
	prev := localDefenseSnapshot()
	t.Cleanup(func() {
		for _, c := range consumers {
			ForgetPanelDefense(c)
		}
		SetDefenseConfig(prev)
	})
}

func localDefenseSnapshot() DefenseConfig {
	defenseMu.Lock()
	defer defenseMu.Unlock()
	return localDefense
}

func mustPanel(t *testing.T, rev uint64, mode, l2, l3, l4, l5 string) PanelDefense {
	t.Helper()
	p, err := ParsePanelDefense(rev, mode, l2, l3, l4, l5)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 没有面板设置时就是本机配置；面板设置过之后各级以面板为准；撤掉后回到本机基线。
func TestPanelDefenseOverridesLevelsButNotLocalCap(t *testing.T) {
	resetPanelDefense(t, "p1")
	local := localEnforceConfig() // 本机写了 mode: enforce；各级基线 L2 enforce，L3/L4/L5 monitor
	SetDefenseConfig(local)
	if CurrentDefenseConfig().effective(LevelL3) != DefenseMonitor {
		t.Fatal("前置条件：本机基线 L3 是 monitor")
	}

	SetPanelDefense("p1", mustPanel(t, 1, "enforce", "enforce", "enforce", "monitor", "off"))
	cur := CurrentDefenseConfig()
	if cur.effective(LevelL3) != DefenseEnforce || cur.effective(LevelL5) != DefenseOff {
		t.Fatalf("面板应能把 L3 开到 enforce、把 L5 关掉：L3=%s L5=%s", cur.effective(LevelL3), cur.effective(LevelL5))
	}

	// 面板关总开关：整层 off。
	SetPanelDefense("p1", mustPanel(t, 2, "off", "enforce", "enforce", "enforce", "enforce"))
	if CurrentDefenseConfig().effective(LevelL2) != DefenseOff {
		t.Fatal("面板总开关 off 应关掉所有级别")
	}

	// 本机写了 off：面板写 enforce 也越不过去。
	local.Master = DefenseOff
	SetDefenseConfig(local)
	SetPanelDefense("p1", mustPanel(t, 3, "enforce", "enforce", "enforce", "enforce", "enforce"))
	if cur := CurrentDefenseConfig(); cur.Master != DefenseOff || cur.effective(LevelL2) != DefenseOff {
		t.Fatalf("本机 off 必须压过面板的 enforce：master=%s L2=%s", cur.Master, cur.effective(LevelL2))
	}

	// 本机 monitor 同样是上限。
	local.Master = DefenseMonitor
	SetDefenseConfig(local)
	if cur := CurrentDefenseConfig(); cur.effective(LevelL2) != DefenseMonitor {
		t.Fatalf("本机 monitor 是上限：L2=%s", cur.effective(LevelL2))
	}

	// 撤掉面板设置：回到本机基线（L3 monitor）。
	local.Master = DefenseEnforce
	SetDefenseConfig(local)
	ForgetPanelDefense("p1")
	if cur := CurrentDefenseConfig(); cur.effective(LevelL3) != DefenseMonitor || cur.effective(LevelL2) != DefenseEnforce {
		t.Fatalf("撤掉后应回到本机基线：L2=%s L3=%s", cur.effective(LevelL2), cur.effective(LevelL3))
	}
}

// 一个进程接多个面板：取最小，任何一个面板关了就是关了。
func TestPanelDefenseTakesMinimumAcrossPanels(t *testing.T) {
	resetPanelDefense(t, "a", "b")
	SetDefenseConfig(localEnforceConfig())
	SetPanelDefense("a", mustPanel(t, 1, "enforce", "enforce", "enforce", "enforce", "enforce"))
	SetPanelDefense("b", mustPanel(t, 1, "enforce", "monitor", "off", "enforce", "enforce"))
	cur := CurrentDefenseConfig()
	if cur.effective(LevelL2) != DefenseMonitor || cur.effective(LevelL3) != DefenseOff || cur.effective(LevelL4) != DefenseEnforce {
		t.Fatalf("多面板应逐级取最小：L2=%s L3=%s L4=%s", cur.effective(LevelL2), cur.effective(LevelL3), cur.effective(LevelL4))
	}
	ForgetPanelDefense("b")
	if cur := CurrentDefenseConfig(); cur.effective(LevelL3) != DefenseEnforce {
		t.Fatalf("去掉 b 之后只剩 a：L3=%s", cur.effective(LevelL3))
	}
}

// 乱序到达的旧修订号不能覆盖新设置；修订号随统计带回。
func TestPanelDefenseIgnoresStaleRevisionAndReportsApplied(t *testing.T) {
	resetPanelDefense(t, "p1")
	SetDefenseConfig(localEnforceConfig())
	SetPanelDefense("p1", mustPanel(t, 5, "enforce", "enforce", "monitor", "monitor", "monitor"))
	SetPanelDefense("p1", mustPanel(t, 4, "off", "off", "off", "off", "off"))
	if CurrentDefenseConfig().Master != DefenseEnforce {
		t.Fatal("旧修订号不该覆盖新设置")
	}
	g, clk := newTestGuard(t)
	w := g.drainWindow("p1", clk.now())
	if w.Stats.AppliedSettingsRevision != 5 {
		t.Fatalf("统计应带回已应用修订号 5，得 %d", w.Stats.AppliedSettingsRevision)
	}
	if w.Stats.EffectiveLevels != "L2=enforce,L3=monitor,L4=monitor,L5=monitor" {
		t.Fatalf("统计里的生效级别不对：%q", w.Stats.EffectiveLevels)
	}
	if other := g.drainWindow("someone-else", clk.now()); other.Stats.AppliedSettingsRevision != 0 {
		t.Fatalf("别的取数方没收到过设置，修订号应为 0，得 %d", other.Stats.AppliedSettingsRevision)
	}
}

// 任何一项不合法就整份拒绝，原设置不变。
func TestPanelDefenseRejectsInvalid(t *testing.T) {
	resetPanelDefense(t, "p1")
	SetDefenseConfig(localEnforceConfig())
	nc := &NativeCore{}
	good := core.PanelDefenseSettings{Revision: 1, Mode: "enforce", Level2: "enforce", Level3: "off", Level4: "monitor", Level5: "monitor"}
	if err := nc.ApplyPanelDefense("p1", good); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*core.PanelDefenseSettings){
		"bad mode":   func(s *core.PanelDefenseSettings) { s.Mode = "on" },
		"empty mode": func(s *core.PanelDefenseSettings) { s.Mode = "" },
		"bad l2":     func(s *core.PanelDefenseSettings) { s.Level2 = "loud" },
		"bad l3":     func(s *core.PanelDefenseSettings) { s.Level3 = "" },
		"bad l4":     func(s *core.PanelDefenseSettings) { s.Level4 = "ENFORCE" },
		"bad l5":     func(s *core.PanelDefenseSettings) { s.Level5 = "x" },
	} {
		bad := good
		bad.Revision = 9
		mutate(&bad)
		if err := nc.ApplyPanelDefense("p1", bad); err == nil {
			t.Errorf("%s: 应拒绝", name)
		}
	}
	if CurrentDefenseConfig().effective(LevelL3) != DefenseOff || panelDefenseRevision("p1") != 1 {
		t.Fatal("被拒的设置不该改动原有设置")
	}
}

// 面板关掉 L2 之后，来源守卫真的不再限制握手并发。
func TestPanelDefenseSwitchChangesGuardBehavior(t *testing.T) {
	resetPanelDefense(t, "p1")
	g, _ := newTestGuard(t)
	failN(g, "198.51.100.77", int(sourceDegradeFails)+10)
	var held []guardSlot
	acquire := func() bool {
		var s guardSlot
		ok := g.acquireHandshake(tcpAddr("198.51.100.77"), &s)
		if ok {
			held = append(held, s)
		}
		return ok
	}
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		if !acquire() {
			t.Fatalf("降级线之内第 %d 条不该被限", i)
		}
	}
	if acquire() {
		t.Fatal("前置条件：L2 enforce 时第 5 条应被限")
	}
	SetPanelDefense("p1", mustPanel(t, 1, "enforce", "off", "monitor", "monitor", "monitor"))
	if !acquire() {
		t.Fatal("面板把 L2 关掉之后不该再限制握手并发")
	}
	SetPanelDefense("p1", mustPanel(t, 2, "enforce", "enforce", "monitor", "monitor", "monitor"))
	if acquire() {
		t.Fatal("面板重新打开 L2 之后应恢复限制")
	}
	for i := range held {
		held[i].release()
	}
	_ = time.Second
}
