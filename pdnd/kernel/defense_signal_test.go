package kernel

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"

	"github.com/aegispanel/nodeagent/internal/reality"
)

func TestScenarioFor(t *testing.T) {
	hello := tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}
	cases := []struct {
		name string
		ev   ConnError
		want Scenario
	}{
		{"auth", ConnError{Stage: StageSession, Err: base.MarkConnError(base.ConnErrAuth, errors.New("trojan user proof rejected"))}, ScenarioAuthFail},
		{"replay", ConnError{Stage: StageSession, Err: base.MarkReplay(errors.New("vmess: replayed auth id"))}, ScenarioReplayHit},
		{"limit", ConnError{Stage: StageSession, Err: base.DeviceLimitError("vless")}, ScenarioNone},
		{"upstream", ConnError{Stage: StageSession, Err: base.MarkConnError(base.ConnErrUpstream, errors.New("dial"))}, ScenarioNone},
		{"tls garbage", ConnError{Stage: StageTLSHandshake, Err: hello}, ScenarioTLSGarbage},
		{"handshake timeout", ConnError{Stage: StageTLSHandshake, Err: os.ErrDeadlineExceeded}, ScenarioSlowHandshake},
		{"handshake reset", ConnError{Stage: StageTLSHandshake, Err: syscall.ECONNRESET}, ScenarioHandshakeReset},
		{"handshake truncated", ConnError{Stage: StageTLSHandshake, Err: io.ErrUnexpectedEOF}, ScenarioHandshakeReset},
		{"session garbage", ConnError{Stage: StageSession, Err: errors.New("bad request header")}, ScenarioProtocolGarbage},
		{"session reset", ConnError{Stage: StageSession, Err: syscall.EPIPE}, ScenarioHandshakeReset},
		{"throttled", ConnError{Stage: StageTLSHandshake, Err: errSourceThrottled}, ScenarioHandshakeThrottled},
		{"reality reject", ConnError{Stage: StageTLSHandshake, Err: &reality.RejectedError{}}, ScenarioRealityReject},
		{"canceled", ConnError{Stage: StageSession, Err: context.Canceled}, ScenarioNone},
		{"nil", ConnError{}, ScenarioNone},
	}
	for _, tc := range cases {
		if got := scenarioFor(tc.ev); got != tc.want {
			t.Errorf("%s: 得到 %s，期望 %s", tc.name, got, tc.want)
		}
	}
	for sc := Scenario(1); sc < numScenarios; sc++ {
		if sc.String() == "invalid" || scenarioNames[sc] == "" {
			t.Errorf("场景 %d 没有名字", sc)
		}
	}
}

// 漏斗：适配器上报的失败（即使没挂观测钩子）会变成信号。
func TestConnErrorFunnelEmitsSignals(t *testing.T) {
	g, _ := newTestGuard(t)
	reportAdapterConnErrorAddr(nil, "in-a", "trojan", StageSession, tcpAddr("198.51.100.90"), base.MarkConnError(base.ConnErrAuth, errors.New("bad")))
	reportAdapterConnErrorAddr(nil, "in-a", "trojan", StageSession, tcpAddr("198.51.100.90"), io.EOF)
	reportAdapterConnErrorAddr(nil, "in-a", "trojan", StageSession, tcpAddr("198.51.100.90"), base.DeviceLimitError("trojan"))
	e := entryOf(g, "198.51.100.90")
	if e == nil || e.score != scenarioWeights[ScenarioAuthFail] {
		t.Fatalf("只有认证失败应计分，条目 %+v", e)
	}
}

// ---------------------------------------------------------------------------
// 配置文件
// ---------------------------------------------------------------------------

func TestParseDefenseConfig(t *testing.T) {
	d := DefaultDefenseConfig()
	if c, err := ParseDefenseConfig(nil); err != nil || c.Master != d.Master || c.MasterUnset != d.MasterUnset || c.Levels != d.Levels {
		t.Fatalf("空配置应为缺省: %+v %v", c, err)
	}
	c, err := ParseDefenseConfig([]byte(`{"mode":"monitor","levels":{"L2":"off","L3":"enforce"},"limits":{"max_sources":4096,"max_tarpit_total":10,"max_tarpit_per_source":2,"tarpit_delay_ms":500}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Master != DefenseMonitor || c.Levels[LevelL2] != DefenseOff || c.Levels[LevelL3] != DefenseEnforce ||
		c.MaxSources != 4096 || c.MaxTarpitTotal != 10 || c.MaxTarpitPer != 2 || c.TarpitDelay != 500*time.Millisecond {
		t.Fatalf("解析结果不对: %+v", c)
	}
	if c.effective(LevelL3) != DefenseMonitor || c.effective(LevelL2) != DefenseOff {
		t.Fatalf("effective 取较小值: L2=%v L3=%v", c.effective(LevelL2), c.effective(LevelL3))
	}
	for name, bad := range map[string]string{
		"unknown field":  `{"mode":"enforce","oops":1}`,
		"bad mode":       `{"mode":"on"}`,
		"unknown level":  `{"levels":{"L9":"off"}}`,
		"bad level mode": `{"levels":{"L2":"loud"}}`,
		"sources low":    `{"limits":{"max_sources":10}}`,
		"sources high":   `{"limits":{"max_sources":99999999}}`,
		"tarpit total":   `{"limits":{"max_tarpit_total":-1}}`,
		"tarpit delay":   `{"limits":{"tarpit_delay_ms":5}}`,
		"not json":       `mode=off`,
		"wrong type":     `{"mode":5}`,
	} {
		if _, err := ParseDefenseConfig([]byte(bad)); err == nil {
			t.Errorf("%s: 应被拒绝", name)
		}
	}
}

// 配置文件热加载：改了生效；坏文件保留上一份；删了回缺省（没有面板设置时整层 off）；总开关 off 可从文件强制。
func TestWatchDefenseConfig(t *testing.T) {
	prev := CurrentDefenseConfig()
	t.Cleanup(func() { SetDefenseConfig(*prev) })
	SetDefenseConfig(localEnforceConfig()) // 起点是开着的，下面才看得出「文件不存在」把它换成了缺省
	path := filepath.Join(t.TempDir(), "defense.json")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { WatchDefenseConfig(ctx, path, 10*time.Millisecond, nil); close(done) }()
	waitFor := func(what string, cond func(*DefenseConfig) bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond(CurrentDefenseConfig()) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("等待超时：%s（当前 %+v）", what, CurrentDefenseConfig())
	}
	waitFor("文件不存在用缺省", func(c *DefenseConfig) bool { return c.Master == DefenseOff && c.MasterUnset })
	if err := os.WriteFile(path, []byte(`{"mode":"enforce"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("mode=enforce 生效", func(c *DefenseConfig) bool { return c.Master == DefenseEnforce })
	if err := os.WriteFile(path, []byte(`{"mode":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("mode=off 生效", func(c *DefenseConfig) bool { return c.Master == DefenseOff })
	if err := os.WriteFile(path, []byte(`{"mode":"banana"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if CurrentDefenseConfig().Master != DefenseOff {
		t.Fatal("坏文件应保留上一份有效配置")
	}
	if err := os.WriteFile(path, []byte(`{"mode":"monitor","levels":{"L3":"enforce"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("修复后生效", func(c *DefenseConfig) bool { return c.Master == DefenseMonitor && c.Levels[LevelL3] == DefenseEnforce })
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitFor("删除后回缺省", func(c *DefenseConfig) bool { return c.Master == DefenseOff && c.MasterUnset })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 WatchDefenseConfig 应返回")
	}
}

// ---------------------------------------------------------------------------
// 接入点
// ---------------------------------------------------------------------------
