package kernel

import (
	"testing"
	"time"
)

// 缺省是关：本机没写 mode、面板也没给过设置时，节点不拦、不降级、不拖延任何连接，也不解析 ClientHello；
// 面板给了设置就照面板的打开，撤掉后回到关。
//
// 「不拦」按行为验：同一个从没认证过、还带着大量失败记录的来源，握手并发与回落会话都超过
// 防御层开着时的基础上限（128、32），照样全部放行。只把各级调成 monitor 是过不了这条的。
func TestDefenseDefaultIsOffUntilPanelOpens(t *testing.T) {
	resetPanelDefense(t, "p1")
	clock := &guardClock{t: time.Unix(1_800_000_000, 0)}
	g := newSourceGuard(clock.now)
	prevGuard := defaultSourceGuard
	defaultSourceGuard = g
	t.Cleanup(func() { defaultSourceGuard = prevGuard })

	fileWithoutMode, err := ParseDefenseConfig([]byte(`{"infrastructure":["192.0.2.0/24"]}`))
	if err != nil {
		t.Fatal(err)
	}
	emptyFile, err := ParseDefenseConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	// 安装器带 --kernel-defense 时写的就是这样一份：只打开内核层，不写 mode。
	kernelFWOnly, err := ParseDefenseConfig([]byte(`{"kernel_fw":{"enabled":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, local := range map[string]DefenseConfig{
		"没有配置文件":        DefaultDefenseConfig(),
		"空文件":           emptyFile,
		"文件里没写 mode":    fileWithoutMode,
		"只写了 kernel_fw": kernelFWOnly,
	} {
		SetDefenseConfig(local)
		cur := CurrentDefenseConfig()
		if cur.Master != DefenseOff {
			t.Fatalf("%s：总开关应为 off，实际 %s", name, cur.Master)
		}
		for l := LevelL2; l <= LevelL5; l++ {
			if cur.effective(l) != DefenseOff {
				t.Fatalf("%s：L%d 应为 off，实际 %s", name, l, cur.effective(l))
			}
		}
		if fwActive(cur) {
			t.Fatalf("%s：内核层不该工作", name)
		}
	}

	const hostile = "198.51.100.7"
	failN(g, hostile, int(sourceTarpitScore)+50)
	if entryOf(g, hostile) != nil {
		t.Fatal("缺省关着时不该给来源记分")
	}
	if fpObserving() {
		t.Fatal("缺省关着时不该解析 ClientHello")
	}
	handshakes := make([]guardSlot, sourceHandshakeMax+50)
	for i := range handshakes {
		if !g.acquireHandshake(tcpAddr(hostile), &handshakes[i]) {
			t.Fatalf("缺省关着时第 %d 条并发握手被拦了", i+1)
		}
	}
	fallbacks := make([]guardSlot, sourceFallbackMax+10)
	for i := range fallbacks {
		if !g.acquireFallback(tcpAddr(hostile), &fallbacks[i]) {
			t.Fatalf("缺省关着时第 %d 条回落会话被拒了", i+1)
		}
	}
	var tp guardSlot
	if d := g.tarpit(tcpAddr(hostile), &tp); d != 0 {
		t.Fatalf("缺省关着时不该拖延连接，实际拖 %s", d)
	}
	if n := g.throttledHandshakes.Load() + g.refusedFallbacks.Load() + g.tarpitted.Load() + g.wouldDegrade.Load() + g.wouldTarpit.Load(); n != 0 {
		t.Fatalf("缺省关着时不该有任何处置或「本来会处置」的计数，实际 %d", n)
	}

	// 面板打开：本机没写 mode 就不设上限，按面板的来。
	SetPanelDefense("p1", mustPanel(t, 1, "enforce", "enforce", "enforce", "monitor", "monitor"))
	if cur := CurrentDefenseConfig(); cur.Master != DefenseEnforce || cur.effective(LevelL2) != DefenseEnforce || cur.effective(LevelL3) != DefenseEnforce {
		t.Fatalf("面板应能把防御层打开：master=%s L2=%s L3=%s", cur.Master, cur.effective(LevelL2), cur.effective(LevelL3))
	}
	failN(g, hostile, int(sourceDegradeFails)+10)
	held := 0
	for {
		var s guardSlot
		if !g.acquireHandshake(tcpAddr(hostile), &s) {
			break
		}
		if held++; held > sourceHandshakeMaxDegraded {
			t.Fatalf("面板打开后降级来源的握手并发应限在 %d，已放进 %d 条", sourceHandshakeMaxDegraded, held)
		}
	}
	if held != sourceHandshakeMaxDegraded {
		t.Fatalf("面板打开后降级来源应放进 %d 条握手，实际 %d", sourceHandshakeMaxDegraded, held)
	}

	// 面板的设置没了（面板被移除）：回到关。
	ForgetPanelDefense("p1")
	if cur := CurrentDefenseConfig(); cur.Master != DefenseOff {
		t.Fatalf("撤掉面板设置后应回到 off，实际 %s", cur.Master)
	}
	var s guardSlot
	if !g.acquireHandshake(tcpAddr(hostile), &s) {
		t.Fatal("回到缺省后不该再拦这个来源")
	}
}

// 本机写了 mode 就按本机的来，不等面板：写 enforce 是在这台机器上自己打开防御层。
func TestDefenseLocalModeAppliesWithoutPanel(t *testing.T) {
	resetPanelDefense(t)
	local, err := ParseDefenseConfig([]byte(`{"mode":"enforce"}`))
	if err != nil {
		t.Fatal(err)
	}
	if local.MasterUnset {
		t.Fatal("文件写了 mode，不该再算没写")
	}
	SetDefenseConfig(local)
	if cur := CurrentDefenseConfig(); cur.Master != DefenseEnforce || cur.effective(LevelL2) != DefenseEnforce || cur.effective(LevelL3) != DefenseMonitor {
		t.Fatalf("本机写 enforce 应按基线生效：master=%s L2=%s L3=%s", cur.Master, cur.effective(LevelL2), cur.effective(LevelL3))
	}
}
