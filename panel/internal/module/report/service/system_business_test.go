package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// businessFakes 是业务指标与支付渠道连通要的读数：signups、pulls 为 nil 时回 days+1 个 0（不判断）。
type businessFakes struct {
	rhythm    paymentsvc.PaymentRhythm
	signups   []int64
	pulls     []int64
	pings     []paymentsvc.ProviderPing
	pingCalls int
	pingFails map[string]int // 照 payment 的口径记连续没连通的次数
}

func (f *fakePorts) OnlinePaymentRhythm(context.Context, time.Time, time.Time) (paymentsvc.PaymentRhythm, error) {
	return f.business.rhythm, f.err("OnlinePaymentRhythm")
}

func (f *fakePorts) PingAcceptingProviders(context.Context) ([]paymentsvc.ProviderPing, error) {
	f.business.pingCalls++
	res := slices.Clone(f.business.pings)
	fails := map[string]int{}
	for i, r := range res {
		if !r.OK {
			fails[r.Code] = f.business.pingFails[r.Code] + 1
			res[i].Fails = fails[r.Code]
		}
	}
	f.business.pingFails = fails
	return res, f.err("PingAcceptingProviders")
}

func windowsOr(v []int64, days int) []int64 {
	if v == nil {
		return make([]int64, days+1)
	}
	return v
}

func (f *fakePorts) SignupWindows(_ context.Context, _ time.Time, _ time.Duration, days int) ([]int64, error) {
	return windowsOr(f.business.signups, days), f.err("SignupWindows")
}

func (f *fakePorts) FetchWindows(_ context.Context, _ time.Time, _ time.Duration, days int) ([]int64, error) {
	return windowsOr(f.business.pulls, days), f.err("FetchWindows")
}

// 成交空档：门槛 = 近 14 天最长空档（至少 6 小时）告警、它的 1.5 倍（至少 12 小时、最多 48 小时）判不可用；不到 14 笔不判。
func TestJudgePaidGap(t *testing.T) {
	h := time.Hour
	cases := []struct {
		name   string
		count  int64
		maxGap time.Duration
		gap    time.Duration
		want   string
	}{
		{"最长空档 7 小时：7 小时刚好告警", 30, 7 * h, 7 * h, StateWarn},
		{"最长空档 7 小时：差一分钟到 7 小时正常", 30, 7 * h, 7*h - time.Minute, StateOK},
		{"最长空档 7 小时：1.5 倍才 10.5，按下限 12 小时判不可用", 30, 7 * h, 11*h + 59*time.Minute, StateWarn},
		{"最长空档 7 小时：12 小时不可用", 30, 7 * h, 12 * h, StateDown},
		{"最长空档 10 小时：14 小时只告警（1.5 倍是 15）", 30, 10 * h, 14 * h, StateWarn},
		{"最长空档 10 小时：15 小时不可用", 30, 10 * h, 15 * h, StateDown},
		{"最长空档 2 小时：告警按下限 6 小时", 300, 2 * h, 5 * h, StateOK},
		{"最长空档 2 小时：6 小时告警", 300, 2 * h, 6 * h, StateWarn},
		{"最长空档 40 小时：47 小时只告警（上限 48）", 14, 40 * h, 47 * h, StateWarn},
		{"最长空档 40 小时：48 小时不可用", 14, 40 * h, 48 * h, StateDown},
		{"13 笔太稀不判", 13, 2 * h, 100 * h, StateOK},
	}
	for _, c := range cases {
		last := testNow.Add(-c.gap)
		got, msg := judgePaidGap(paymentsvc.PaymentRhythm{Count: c.count, LastAt: &last, MaxGap: c.maxGap}, testNow)
		if got != c.want {
			t.Errorf("%s：state=%s want %s（%s）", c.name, got, c.want, msg)
		}
		if got != StateOK && !strings.Contains(msg, "没有成交") {
			t.Errorf("%s：说明 %q", c.name, msg)
		}
	}
}

// 注册与拉取：比前几天同一时段的中位数，不到一半告警、不到五分之一不可用；中位数低于门槛不判。
func TestJudgeTrend(t *testing.T) {
	cases := []struct {
		cur, base, min int64
		want           string
	}{
		{20, 40, 10, StateOK},   // 正好一半
		{19, 40, 10, StateWarn}, // 47.5%
		{8, 40, 10, StateWarn},  // 正好五分之一
		{7, 40, 10, StateDown},  // 17.5%
		{0, 9, 10, StateOK},     // 基准太小
		{0, 10, 10, StateDown},
	}
	for _, c := range cases {
		if got, _ := judgeTrend("注册", c.cur, c.base, c.min); got != c.want {
			t.Errorf("cur=%d base=%d：%s want %s", c.cur, c.base, got, c.want)
		}
	}
}

// 基准取中位数：前几天有一天搞活动冲到 1000，不抬高基准。
func TestBusinessComponentUsesMedianOfPreviousDays(t *testing.T) {
	e := newTestEnv()
	// [0] 是最近 6 小时，其余是前 6 天同一时段
	e.ports.business.signups = []int64{10, 1000, 30, 34, 26, 40, 28}
	e.ports.business.pulls = []int64{900, 1000, 1100, 950, 1050, 1000, 980}
	c := e.svc.businessComponent(context.Background(), testNow)
	if c.State != StateWarn || c.Metrics["signups_typical"] != int64(32) || c.Metrics["signups_6h"] != int64(10) {
		t.Fatalf("注册 10 不到中位数 32 的一半该 warn（按平均数 198 算会是 down）：%+v", c)
	}
	if !strings.Contains(c.Message, "注册 10 次") || strings.Contains(c.Message, "订阅拉取") {
		t.Fatalf("说明只该提注册：%q", c.Message)
	}
	e.ports.business.signups = []int64{7, 1000, 30, 34, 26, 40, 28}
	if c := e.svc.businessComponent(context.Background(), testNow); c.State != StateWarn {
		t.Fatalf("7 不低于 32 的五分之一（6.4）仍是 warn：%+v", c)
	}
	e.ports.business.signups = []int64{6, 1000, 30, 34, 26, 40, 28}
	if c := e.svc.businessComponent(context.Background(), testNow); c.State != StateDown {
		t.Fatalf("6 低于 6.4 该 down：%+v", c)
	}

	// 一项读失败：其余照判，说明里点名
	e.ports.business.signups = nil
	e.ports.errFor["FetchWindows"] = context.DeadlineExceeded
	c = e.svc.businessComponent(context.Background(), testNow)
	if c.State != StateUnknown || !strings.Contains(c.Message, "读不到订阅拉取记录") || c.Metrics["signups_6h"] != int64(0) {
		t.Fatalf("拉取读失败：其余照读、整体 unknown（不当成恢复）：%+v", c)
	}
	// 读失败也不掩盖别的项判出的不可用
	e.ports.business.signups = []int64{0, 40, 40, 40, 40, 40, 40}
	if c := e.svc.businessComponent(context.Background(), testNow); c.State != StateDown || !strings.Contains(c.Message, "读不到订阅拉取记录") {
		t.Fatalf("注册骤降加拉取读失败该 down：%+v", c)
	}
	e.ports.business.signups = nil
	e.ports.errFor["SignupWindows"] = context.DeadlineExceeded
	e.ports.errFor["OnlinePaymentRhythm"] = context.DeadlineExceeded
	if c := e.svc.businessComponent(context.Background(), testNow); c.State != StateUnknown {
		t.Fatalf("全读不到该 unknown：%+v", c)
	}
}

// 管理员关掉或刷新系统状态页时请求被取消，正在跑的读数都回 context canceled：这不是读失败，不记 warn
// （12-29 生产上每次离开页面记三行「读取成交节奏失败」「读取业务走势失败」）。ctx 没被取消的同样错误照记。
func TestSystemStatusCanceledByCallerLogsNoWarn(t *testing.T) {
	e := newTestEnv()
	for _, name := range []string{"OnlinePaymentRhythm", "SignupWindows", "FetchWindows"} {
		e.ports.errFor[name] = context.Canceled
	}
	e.store.errFor["DatabaseStats"] = context.Canceled

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	core, logs := observer.New(zap.WarnLevel)
	_, _ = e.svc.SystemStatus(plog.With(ctx, zap.New(core)))
	if logs.Len() != 0 {
		t.Fatalf("调用方取消不该记 warn：%+v", logs.All())
	}

	core, logs = observer.New(zap.WarnLevel)
	_, _ = e.svc.SystemStatus(plog.With(context.Background(), zap.New(core)))
	if logs.FilterMessage("读取业务走势失败").Len() != 2 || logs.FilterMessage("读取成交节奏失败").Len() != 1 || logs.FilterMessage("读取数据库统计失败").Len() != 1 {
		t.Fatalf("请求没被取消时读失败照记 warn：%+v", logs.All())
	}
}

// 成交空档不可用进告警中心，标题用「业务指标」。
func TestBusinessComponentPaidGapAlerts(t *testing.T) {
	e := newTestEnv()
	last := testNow.Add(-13 * time.Hour)
	e.ports.business.rhythm = paymentsvc.PaymentRhythm{Count: 120, LastAt: &last, MaxGap: 8 * time.Hour}
	e.svc.EvaluateSystemAlerts(context.Background())
	var got []string
	for _, a := range e.ports.sysAlerts {
		got = append(got, a.Component)
		if a.Component == "business_activity" && (a.Name != "业务指标" || !strings.Contains(a.Message, "13 小时没有成交")) {
			t.Fatalf("告警内容：%+v", a)
		}
	}
	if !slices.Contains(got, "business_activity") {
		t.Fatalf("13 小时没成交（最长空档 8 小时，门槛 12）该告警：%v", got)
	}
}

func failingPing(code string) paymentsvc.ProviderPing {
	return paymentsvc.ProviderPing{Code: code, DisplayName: "渠道" + code, Reason: "渠道在规定时间内没有应答"}
}

// 定时连通测试：每小时测一次；没连通的 5 分钟后复测，连续两次才不可用、进告警，连通了自动收口。
func TestPaymentPingsScheduleAndAlerts(t *testing.T) {
	e := newTestEnv()
	now := testNow
	e.svc.now = func() time.Time { return now }
	ctx := context.Background()

	if c := e.svc.paymentChannelsComponent(now); c.State != StateUnknown {
		t.Fatalf("没测过该 unknown：%+v", c)
	}

	e.ports.business.pings = []paymentsvc.ProviderPing{{Code: "a", DisplayName: "甲", OK: true}, failingPing("b")}
	e.svc.EvaluateSystemAlerts(ctx)
	c := e.svc.paymentChannelsComponent(now)
	if e.ports.business.pingCalls != 1 || c.State != StateWarn || c.Metrics["failed"] != 1 || c.Metrics["providers"] != 2 {
		t.Fatalf("第一次没连通是 warn：calls=%d %+v", e.ports.business.pingCalls, c)
	}
	if hasAlert(e, "payment_channels") {
		t.Fatal("一次没连通不该告警")
	}

	// 4 分钟后还不到复测时间
	now = now.Add(4 * time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	if e.ports.business.pingCalls != 1 {
		t.Fatal("不到 5 分钟不该复测")
	}
	now = now.Add(time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	c = e.svc.paymentChannelsComponent(now)
	if e.ports.business.pingCalls != 2 || c.State != StateDown || !strings.Contains(c.Message, "渠道b（渠道在规定时间内没有应答）") {
		t.Fatalf("连续两次没连通该 down：calls=%d %+v", e.ports.business.pingCalls, c)
	}
	if !hasAlert(e, "payment_channels") {
		t.Fatalf("连续两次没连通该告警：%+v", e.ports.sysAlerts)
	}

	// 甲这一轮才第一次没连通：告警里分开说，不把它算进「连续两次」
	e.ports.business.pings[0] = failingPing("a")
	now = now.Add(5 * time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	c = e.svc.paymentChannelsComponent(now)
	if c.Message != "支付渠道连不通（连续两次）：渠道b（渠道在规定时间内没有应答）；另有刚没连通一次、5 分钟后复测的：渠道a（渠道在规定时间内没有应答）" {
		t.Fatalf("down 与刚失败一次的要分开：%q", c.Message)
	}
	e.ports.business.pings[0] = paymentsvc.ProviderPing{Code: "a", DisplayName: "甲", OK: true}

	// 连通了：下一轮复测后回到 ok，告警收口；之后一小时内不再测
	e.ports.business.pings[1].OK, e.ports.business.pings[1].Reason = true, ""
	e.ports.resolved = nil
	now = now.Add(5 * time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	if c := e.svc.paymentChannelsComponent(now); c.State != StateOK {
		t.Fatalf("连通后该 ok：%+v", c)
	}
	if !slices.Contains(e.ports.resolved[0], "payment_channels") {
		t.Fatalf("恢复后该收口：%v", e.ports.resolved)
	}
	now = now.Add(59 * time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	if e.ports.business.pingCalls != 4 {
		t.Fatalf("都连通时一小时内不再测：calls=%d", e.ports.business.pingCalls)
	}
	now = now.Add(time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	if e.ports.business.pingCalls != 5 {
		t.Fatalf("满一小时再测：calls=%d", e.ports.business.pingCalls)
	}

	// 中间连通过一次，计数从头算：再没连通是 warn，不是 down
	e.ports.business.pings[1] = failingPing("b")
	now = now.Add(time.Hour)
	e.svc.EvaluateSystemAlerts(ctx)
	if c := e.svc.paymentChannelsComponent(now); c.State != StateWarn {
		t.Fatalf("连通过之后再没连通是第一次：%+v", c)
	}

	// 没有收新单的在线渠道：ok
	e.ports.business.pings = nil
	now = now.Add(5 * time.Minute)
	e.svc.EvaluateSystemAlerts(ctx)
	if c := e.svc.paymentChannelsComponent(now); c.State != StateOK || c.Metrics["providers"] != 0 {
		t.Fatalf("没有在线渠道该 ok：%+v", c)
	}
}

func hasAlert(e *testEnv, component string) bool {
	return slices.ContainsFunc(e.ports.sysAlerts, func(a notifysvc.SystemAlert) bool { return a.Component == component })
}
