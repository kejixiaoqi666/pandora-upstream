package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func simRows(userID *uuid.UUID, ip, ua string, n int, start time.Time, step time.Duration) []FetchRow {
	out := make([]FetchRow, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, FetchRow{At: start.Add(time.Duration(i) * step), IP: ip, UserAgent: ua, Family: "clash", Result: "ok", UserID: userID})
	}
	return out
}

func simService(cl ipintel.Class) *Service {
	s := New(nil, nil, nil)
	s.UseIPClass(fakeClass{cl: cl})
	s.now = func() time.Time { return t0 }
	return s
}

func snapOf(st model.Settings, rules ...model.Rule) *snapshot { return buildSnapshot(st, rules) }

func TestSimulateCountsWhatEachSettingWouldDo(t *testing.T) {
	u1, u2 := uuid.New(), uuid.New()
	rows := append(simRows(&u1, "203.0.113.1", "clash.meta", 3, t0, time.Second),
		simRows(&u2, "198.51.100.7", "python-requests/2.0", 2, t0, time.Second)...)

	// 什么都没开：全部放行
	out := simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(model.Settings{Mode: ModeMonitor}), rows)
	if out.Rows != 5 || out.Pass != 5 || out.WouldBlock != 0 {
		t.Fatalf("没开任何开关应全放行：%+v", out)
	}

	// 拦脚本 UA：只有 u2 的两条
	out = simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(model.Settings{Mode: ModeMonitor}, rule(KindUA, ActionDeny, ScopeAll, "python-requests")), rows)
	if out.WouldBlock != 2 || out.IPs != 1 || out.Accounts != 1 || out.Pass != 3 {
		t.Fatalf("UA 名单应只命中 u2 的 2 条：%+v", out)
	}
	if len(out.ByReason) != 1 || out.ByReason[0].Reason != ReasonUADeny || out.Top[0].IP != "198.51.100.7" || out.Top[0].Accounts != 1 {
		t.Fatalf("原因与头部来源不对：%+v", out)
	}

	// 放行名单压过拦截
	out = simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(model.Settings{Mode: ModeMonitor},
		rule(KindUA, ActionDeny, ScopeAll, "python-requests"), rule(KindIP, ActionAllow, ScopeAll, "198.51.100.7")), rows)
	if out.WouldBlock != 0 {
		t.Fatalf("IP 放行应压过 UA 拦截：%+v", out)
	}
}

func TestSimulateRatePerMinuteCountsWithinTheSameMinute(t *testing.T) {
	u := uuid.New()
	// 同一分钟 5 次，下一分钟 2 次；上限 3 → 第一分钟的第 4、5 次超限，第二分钟不超
	rows := append(simRows(&u, "203.0.113.1", "clash.meta", 5, t0, time.Second), simRows(&u, "203.0.113.1", "clash.meta", 2, t0.Add(time.Minute), time.Second)...)
	out := simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(model.Settings{Mode: ModeMonitor, SubIPPerMinute: 3}), rows)
	if out.WouldBlock != 2 || out.Pass != 5 {
		t.Fatalf("应有 2 次超限：%+v", out)
	}
}

func TestSimulateScoreLinesPickObserveHoneypotBlock(t *testing.T) {
	u := uuid.New()
	rows := simRows(&u, "203.0.113.1", "curl/8.0", 1, t0, time.Second) // 脚本 UA 50 分
	for _, c := range []struct {
		st   model.Settings
		want func(SimResult) bool
		name string
	}{
		{model.Settings{ScoreObserve: 30}, func(r SimResult) bool { return r.Observe == 1 && r.WouldBlock == 0 }, "只到观察线"},
		{model.Settings{ScoreObserve: 30, ScoreHoneypot: 50}, func(r SimResult) bool { return r.WouldHoneypot == 1 }, "到蜜罐线"},
		{model.Settings{ScoreObserve: 30, ScoreHoneypot: 40, ScoreBlock: 50}, func(r SimResult) bool { return r.WouldBlock == 1 }, "到拦截线"},
	} {
		out := simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(c.st), rows)
		if !c.want(out) {
			t.Errorf("%s：%+v", c.name, out)
		}
	}
}

func TestSimulateSkipsRowsWithoutUsableIP(t *testing.T) {
	rows := []FetchRow{{At: t0, IP: "", Result: "ok"}, {At: t0, IP: "not-an-ip", Result: "ok"}}
	if out := simulateRows(context.Background(), simService(ipintel.Class{}), snapOf(model.Settings{}), rows); out.Rows != 0 {
		t.Fatalf("没有可用 IP 的行不该计入：%+v", out)
	}
}

func TestEnumTrackerCountsDistinctTokensInsideWindow(t *testing.T) {
	tr := newEnumTracker()
	now := t0
	for i := 0; i < 5; i++ {
		tr.note("203.0.113.1", string(rune('a'+i)), now)
	}
	tr.note("203.0.113.1", "a", now) // 同一个令牌再试不增加
	if got := tr.count("203.0.113.1", now); got != 5 {
		t.Fatalf("应为 5 个不同令牌，得到 %d", got)
	}
	if got := tr.count("203.0.113.1", now.Add(enumWindow+time.Second)); got != 0 {
		t.Fatalf("窗口过了应清零，得到 %d", got)
	}
	if got := tr.count("198.51.100.9", now); got != 0 {
		t.Fatalf("没试过的来源应为 0，得到 %d", got)
	}
}

func TestCheckFlagsTokenEnumerationOnSubscriptionOnly(t *testing.T) {
	s := newTestService(ModeEnforce, 0, nil)
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubEnumLimit: 3}, nil))
	ctx := context.Background()
	for _, tok := range []string{"token-aaaaaaaa", "token-bbbbbbbb"} {
		s.NoteDenied(ctx, "203.0.113.1", tok)
	}
	if got := s.Check(ctx, ScopeSubscription, "203.0.113.1", "clash", "real-token-1"); got != DecisionPass {
		t.Fatalf("才试了 2 个，不到上限应放行：%s", got)
	}
	s.NoteDenied(ctx, "203.0.113.1", "token-cccccccc")
	if got := s.Check(ctx, ScopeSubscription, "203.0.113.1", "clash", "real-token-1"); got != DecisionBlock {
		t.Fatalf("试满 3 个应拦：%s", got)
	}
	if got := s.Check(ctx, ScopeSubscription, "198.51.100.9", "clash", "real-token-1"); got != DecisionPass {
		t.Fatalf("别的来源不受影响：%s", got)
	}
	if got := s.Check(ctx, ScopeSite, "203.0.113.1", "clash", ""); got != DecisionPass {
		t.Fatalf("网站范围不看猜链接：%s", got)
	}
}

func TestEnumDisabledByDefaultRecordsNothing(t *testing.T) {
	s := newTestService(ModeEnforce, 0, nil)
	for i := 0; i < 50; i++ {
		s.NoteDenied(context.Background(), "203.0.113.1", "token-"+string(rune('a'+i%26))+"xxxxxxx")
	}
	if got := s.enum.count("203.0.113.1", t0); got != 0 {
		t.Fatalf("上限为 0 时不该记录：%d", got)
	}
}

func TestCanonicalEvidenceIsStableAcrossKeyOrder(t *testing.T) {
	a, sumA := canonicalEvidence([]byte(`{"b":1,"a":{"y":2,"x":[1,2]}}`))
	b, sumB := canonicalEvidence([]byte(`{ "a" : {"x":[1,2], "y":2}, "b":1 }`))
	if string(a) != string(b) || string(sumA) != string(sumB) || len(sumA) != 32 {
		t.Fatalf("键顺序不同的同一份证据应得到同一个规范形式和哈希：%s / %s", a, b)
	}
	_, sumC := canonicalEvidence([]byte(`{"a":{"x":[1,2],"y":3},"b":1}`))
	if string(sumA) == string(sumC) {
		t.Fatal("内容变了哈希必须变")
	}
}

func TestDiffJSONListsOnlyChangedPaths(t *testing.T) {
	var a, b any
	_ = json.Unmarshal([]byte(`{"verdict":{"score":60,"rules":2},"hits":[1,2],"email":"u@example.test","gone":1}`), &a)
	_ = json.Unmarshal([]byte(`{"verdict":{"score":85,"rules":3},"hits":[1,2],"email":"u@example.test","new":true}`), &b)
	got := map[string]string{}
	for _, d := range diffJSON("", a, b) {
		got[d.Path] = string(d.From) + "->" + string(d.To)
	}
	want := map[string]string{"verdict.score": "60->85", "verdict.rules": "2->3", "gone": "1->null", "new": "null->true"}
	if len(got) != len(want) {
		t.Fatalf("差异路径不对：%v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s：应为 %s，得到 %s", k, v, got[k])
		}
	}
}
