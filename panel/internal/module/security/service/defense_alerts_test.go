package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

var alertNow = time.Date(2026, 10, 31, 12, 30, 0, 0, time.UTC)

func alertRow(over func(*repo.DefenseServerRow)) repo.DefenseServerRow {
	r := repo.DefenseServerRow{
		ServerID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), ServerName: "hk-1", BootID: "boot-a",
		ReportedAt: alertNow.Add(-time.Minute), RulesSeq: 7,
	}
	if over != nil {
		over(&r)
	}
	return r
}

func alertKeys(as []DefenseAlert) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.Key
	}
	return out
}

// alertStuck 是「面板已是第 8 版、3 天前签发」（早于各用例的上报时间）：alertRow 默认停在第 7 版、1 分钟前上报，算卡在旧包。
var alertStuck = bundleHead{Seq: 8, IssuedAt: alertNow.Add(-72 * time.Hour), Known: true}

// alertDay 是 alertNow 的 UTC 日（合并告警的去重键后缀）。
const alertDay = "20261031"

// 健康的节点不产生告警。
func TestDefenseAlertsQuietWhenHealthy(t *testing.T) {
	if got := defenseAlerts(alertStuck, []repo.DefenseServerRow{alertRow(nil)}, nil, alertNow); len(got) != 0 {
		t.Fatalf("健康节点不该有告警：%+v", got)
	}
	if got := defenseAlerts(alertStuck, nil, nil, alertNow); len(got) != 0 {
		t.Fatalf("没有数据不该有告警：%+v", got)
	}
}

// 断路器、拒收、熄火各一条；拒收数里断路器拦下的不重复计。
func TestDefenseAlertsPerNodeKinds(t *testing.T) {
	rows := []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected, r.Tripped, r.Panics = 2, 5, true, 9 })}
	got := defenseAlerts(alertStuck, rows, nil, alertNow)
	if want := []string{"breaker:" + alertDay, "rejected:" + alertDay, "tripped:" + alertDay}; strings.Join(alertKeys(got), "|") != strings.Join(want, "|") {
		t.Fatalf("得 %v，期望 %v", alertKeys(got), want)
	}
	for _, a := range got {
		if a.Server != "hk-1" || a.Title == "" || a.Detail == "" || a.Advice == "" {
			t.Fatalf("每条告警都要有标题、节点名、说明与建议：%+v", a)
		}
	}
	if !strings.Contains(got[0].Detail, "2 次") || !strings.Contains(got[0].Detail, "第 7 版") {
		t.Fatalf("断路器说明里要有次数与版本：%q", got[0].Detail)
	}
	if !strings.Contains(got[1].Detail, "3 次") {
		t.Fatalf("拒收说明里是扣掉断路器后的次数：%q", got[1].Detail)
	}
	if !strings.Contains(got[2].Detail, "9 次") {
		t.Fatalf("熄火说明里要有 panic 次数：%q", got[2].Detail)
	}
	// 建议要能照着做：断路器那条要指明去哪个页面做什么、并提醒不要绕开关；熄火那条要指明看日志与重启
	for _, c := range []struct{ text, contains string }{
		{got[0].Advice, "拦截规则"}, {got[0].Advice, "不要靠关节点上的开关绕过"}, {got[1].Advice, "节点版本太旧"},
		{got[2].Advice, "panic"}, {got[2].Advice, "重启"},
	} {
		if !strings.Contains(c.text, c.contains) {
			t.Errorf("建议里应提到 %q：%q", c.contains, c.text)
		}
	}
}

// 拒收全是断路器拦下的：只发断路器，不再发拒收；拒收数比断路器少（异常数据）也不发负数。
func TestDefenseAlertsRejectedExcludesBreaker(t *testing.T) {
	only := alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected = 2, 2 })
	if got := alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{only}, nil, alertNow)); len(got) != 1 || !strings.HasPrefix(got[0], "breaker:") {
		t.Fatalf("得 %v", got)
	}
	odd := alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected = 3, 1 })
	if got := alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{odd}, nil, alertNow)); len(got) != 1 || !strings.HasPrefix(got[0], "breaker:") {
		t.Fatalf("拒收数小于断路器数时不该有拒收告警：%v", got)
	}
	rejectedOnly := alertRow(func(r *repo.DefenseServerRow) { r.RulesRejected = 1 })
	if got := alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{rejectedOnly}, nil, alertNow)); len(got) != 1 || got[0] != "rejected:"+alertDay {
		t.Fatalf("得 %v", got)
	}
}

// 失联节点（上报超过 15 分钟）最后一次的状态不再触发告警；恰好 15 分钟还算在线。
func TestDefenseAlertsStaleNodesAreSilent(t *testing.T) {
	bad := func(age time.Duration) repo.DefenseServerRow {
		return alertRow(func(r *repo.DefenseServerRow) { r.RulesRejected, r.ReportedAt = 1, alertNow.Add(-age) })
	}
	if got := defenseAlerts(alertStuck, []repo.DefenseServerRow{bad(alertFresh)}, nil, alertNow); len(got) != 1 {
		t.Fatalf("恰好 %v 仍算在线：%v", alertFresh, got)
	}
	if got := defenseAlerts(alertStuck, []repo.DefenseServerRow{bad(alertFresh + time.Second)}, nil, alertNow); len(got) != 0 {
		t.Fatalf("超过 %v 视为失联：%v", alertFresh, got)
	}
}

// 去重键含节点启动 id：重启是新的一次，不同服务器互不干扰；累计数不进键（见 TestDefenseAlertKeyIgnoresCounters）。
func TestDefenseAlertKeysDistinguishEvents(t *testing.T) {
	key := func(mod func(*repo.DefenseServerRow)) string {
		return defenseAlerts(alertStuck, []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) { r.RulesRejected = 1; mod(r) })}, nil, alertNow)[0].Key
	}
	base := key(func(*repo.DefenseServerRow) {})
	if key(func(*repo.DefenseServerRow) {}) != base {
		t.Fatal("同样的状态键必须稳定")
	}
	// 合并告警：键只含类别与 UTC 日，重启、换服务器都不换键（同一天只一条）；跨日才换
	for name, mod := range map[string]func(*repo.DefenseServerRow){
		"重启":   func(r *repo.DefenseServerRow) { r.BootID = "boot-b" },
		"换服务器": func(r *repo.DefenseServerRow) { r.ServerID = uuid.MustParse("22222222-2222-2222-2222-222222222222") },
	} {
		if key(mod) != base {
			t.Errorf("%s 不该换键（同一天合并成一条）", name)
		}
	}
	next := defenseAlerts(alertStuck, []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) { r.RulesRejected = 1 })}, nil, alertNow.Add(24*time.Hour-time.Minute))
	if len(next) != 0 {
		t.Fatalf("上报时间已超过 %v 的节点次日不该再告警：%v", alertFresh, next)
	}
	nextDay := alertRow(func(r *repo.DefenseServerRow) { r.RulesRejected, r.ReportedAt = 1, alertNow.Add(24*time.Hour) })
	if got := defenseAlerts(alertStuck, []repo.DefenseServerRow{nextDay}, nil, alertNow.Add(24*time.Hour)); len(got) != 1 || got[0].Key == base {
		t.Fatalf("跨 UTC 日应换键：%v", got)
	}
	if key(func(r *repo.DefenseServerRow) { r.ServerName = "改名了"; r.RulesSeq = 6; r.ReportedAt = alertNow }) != base {
		t.Error("改名、规则包版本、上报时间变化不该换键")
	}
	for _, a := range defenseAlerts(alertStuck, []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) {
		r.BreakerTrips, r.RulesRejected, r.Tripped = 99999, 99999, true
		r.BootID = strings.Repeat("b", 64)
	})}, nil, alertNow) {
		if len("defense:"+a.Key) > 200 {
			t.Errorf("加前缀后的去重键 %d 字节，超过库里 200 的限制", len("defense:"+a.Key))
		}
		if len(a.Key) > 150 {
			t.Errorf("键 %d 字节超过 notify 接受的 150", len(a.Key))
		}
	}
}

func hourRows(base time.Time, events ...int64) []repo.DefenseHourRow {
	out := make([]repo.DefenseHourRow, len(events))
	for i, n := range events {
		out[i] = repo.DefenseHourRow{Hour: base.Add(time.Duration(i) * time.Hour), Events: n}
	}
	return out
}

// 激增：上一整点小时的事件数 ≥ 1000 且 ≥ 前 24 小时平均的 10 倍（平均至少按 20 算），前面至少 6 个有数据的小时。
func TestSurgeAlertThresholds(t *testing.T) {
	last := alertNow.Truncate(time.Hour).Add(-time.Hour) // 11:00
	build := func(prev int64, nPrev int, lastEvents int64) []repo.DefenseHourRow {
		var rows []repo.DefenseHourRow
		for i := 0; i < nPrev; i++ {
			rows = append(rows, repo.DefenseHourRow{Hour: last.Add(-time.Duration(nPrev-i) * time.Hour), Events: prev})
		}
		return append(rows, repo.DefenseHourRow{Hour: last, Events: lastEvents})
	}
	cases := []struct {
		name string
		rows []repo.DefenseHourRow
		want bool
	}{
		{"24 小时平均 100，上一小时 1000：恰好 10 倍", build(100, 24, 1000), true},
		{"上一小时 999 不够绝对下限", build(1, 24, 999), false},
		{"1000 条但平均 101（<10 倍）", build(101, 24, 1000), false},
		{"1000 条平均 100 的下一格：平均 100.04", build(100, 24, 1000)[:24], false},
		{"平均很低时按 20 算：200 倍的下限是 1000", build(0, 24, 1000), true},
		{"只有 6 个有数据的小时（平均 = 总数 / 24 = 25）", build(100, 6, 1000), true},
		{"只有 5 个有数据的小时：没有基线", build(1, 5, 5000), false},
		{"上一小时没有数据", build(100, 24, 0)[:24], false},
	}
	for _, c := range cases {
		_, got := surgeAlert(c.rows, alertNow)
		if got != c.want {
			t.Errorf("%s：得 %v 期望 %v", c.name, got, c.want)
		}
	}

	a, ok := surgeAlert(build(100, 24, 5000), alertNow)
	if !ok || a.Key != "surge:"+itoa(last.Unix()) || a.Server != "全部节点" || a.Title == "" || a.Advice == "" {
		t.Fatalf("%+v %v", a, ok)
	}
	if !strings.Contains(a.Detail, "5000 条") || !strings.Contains(a.Detail, "50 倍") || !strings.Contains(a.Detail, "11:00") {
		t.Fatalf("说明里要有小时、条数与倍数：%q", a.Detail)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// 基线只看上一小时之前的 24 小时：更早的小时、当前小时与上一小时本身都不进平均。
func TestSurgeBaselineWindow(t *testing.T) {
	last := alertNow.Truncate(time.Hour).Add(-time.Hour)
	rows := hourRows(last.Add(-30*time.Hour), 1_000_000, 1_000_000, 1_000_000, 1_000_000, 1_000_000, 1_000_000) // 30 ~ 25 小时前：窗口之外，不算
	for i := 1; i <= 6; i++ {
		rows = append(rows, repo.DefenseHourRow{Hour: last.Add(-time.Duration(i) * time.Hour), Events: 10})
	}
	rows = append(rows, repo.DefenseHourRow{Hour: last, Events: 1000}, repo.DefenseHourRow{Hour: last.Add(time.Hour), Events: 7_000_000})
	if _, ok := surgeAlert(rows, alertNow); !ok {
		t.Fatal("窗口之外与当前小时的数据不该抬高基线")
	}
	// 24 小时整的那一小时算在窗口里
	edge := []repo.DefenseHourRow{{Hour: last.Add(-24 * time.Hour), Events: 100_000}}
	for i := 1; i <= 6; i++ {
		edge = append(edge, repo.DefenseHourRow{Hour: last.Add(-time.Duration(i) * time.Hour), Events: 10})
	}
	edge = append(edge, repo.DefenseHourRow{Hour: last, Events: 5000})
	if _, ok := surgeAlert(edge, alertNow); ok {
		t.Fatal("24 小时前整点的大流量应当算进基线（平均 ≈ 4170，5000 不到 10 倍）")
	}
	// 非 UTC 的小时值按 UTC 对齐
	local := []repo.DefenseHourRow{{Hour: last.In(time.FixedZone("x", 8*3600)), Events: 5000}}
	for i := 1; i <= 6; i++ {
		local = append(local, repo.DefenseHourRow{Hour: last.Add(-time.Duration(i) * time.Hour).In(time.FixedZone("x", -5*3600)), Events: 10})
	}
	if _, ok := surgeAlert(local, alertNow); !ok {
		t.Fatal("时区不同的同一时刻应当对齐")
	}
}

type recordingSender struct {
	seen    map[string]int
	order   []string
	failOn  string
	notSent bool
}

func (r *recordingSender) NotifyAdminsDefense(_ context.Context, a DefenseAlert) (bool, error) {
	if r.seen == nil {
		r.seen = map[string]int{}
	}
	r.seen[a.Key]++
	r.order = append(r.order, a.Key)
	if a.Key == r.failOn {
		return false, errors.New("boom")
	}
	return !r.notSent, nil
}

// 没装配告警出口：什么都不做，也不读库。
func TestEvaluateDefenseAlertsWithoutSender(t *testing.T) {
	s := &Service{}
	res, err := s.EvaluateDefenseAlerts(context.Background())
	if err != nil || res != (DefenseAlertResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
}

// 端到端（要连库）：从节点上报落库的规则状态与小时汇总里读出告警，并只排一次；没配群组时什么都没有。
func TestEvaluateDefenseAlertsPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := svc.now().UTC().Truncate(time.Hour)
	clockAt(svc, now)
	seedStuckBundle(t, ctx, svc, 5, now)

	// 先不装配告警出口：什么都不做
	if res, err := svc.EvaluateDefenseAlerts(ctx); err != nil || res != (DefenseAlertResult{}) {
		t.Fatalf("%+v %v", res, err)
	}

	sender := &recordingSender{}
	svc.UseDefenseAlerts(sender)
	// 上一小时的事件激增：前 24 小时每小时 50 条，上一小时 2000 条
	for i := 1; i <= 24; i++ {
		if err := e.exec(ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
			VALUES (?, ?, ('203.0.113.' || ?)::inet, 6, 50, 2)`, now.Add(-time.Duration(i)*time.Hour), server, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.exec(ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		VALUES (?, ?, '203.0.113.9', 6, 2000, 2)`, now.Add(-time.Hour), server); err != nil {
		t.Fatal(err)
	}
	// 节点上报：断路器 1 次、拒收 3 次（合计）、熄火
	rep := DefenseReport{
		BootID: "boot-alert", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Stats: DefenseStats{Mode: "enforce", BreakerTrips: 1, RulesRejected: 3, Tripped: true, Panics: 12, AppliedRulesSeq: 4},
	}
	if err := svc.IngestDefense(ctx, server, rep); err != nil {
		t.Fatal(err)
	}

	res, err := svc.EvaluateDefenseAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Raised != 4 || res.Sent != 4 || len(sender.order) != 4 {
		t.Fatalf("应发 4 条（断路器、拒收、熄火、激增），得 %+v / %v", res, sender.order)
	}
	var kinds []string
	for _, k := range sender.order {
		kinds = append(kinds, strings.SplitN(k, ":", 2)[0])
	}
	if got := strings.Join(kinds, ","); got != "breaker,rejected,tripped,surge" {
		t.Fatalf("告警顺序应按服务器上的类别再是整体激增：%s", got)
	}
	// 再评估一次：状态没变，键逐条相同（真正的去重在 notify 的库里，同键只排一条投递，见 notify 的 PG 测试）
	before := len(sender.order)
	if res, err = svc.EvaluateDefenseAlerts(ctx); err != nil || res.Raised != 4 || res.Sent != 4 {
		t.Fatalf("%+v %v", res, err)
	}
	if strings.Join(sender.order[before:], "|") != strings.Join(sender.order[:before], "|") {
		t.Fatalf("同样的状态键必须稳定：%v → %v", sender.order[:before], sender.order[before:])
	}
}

// 多台服务器同类告警合并成一条：Server 写「N 台节点」，正文按传入顺序（仓储按名字排序）列名字、给总数与单台最多；
// 名字超过 alertNamesMax 个只列前几个再写「等 N 台」。11-26 一次策略变动让 50 台节点各落一条、群里 54 条的回归。
func TestDefenseAlertsMergeAcrossServers(t *testing.T) {
	a := alertRow(func(r *repo.DefenseServerRow) { r.ServerName, r.BreakerTrips, r.RulesRejected = "aaa", 3, 3 })
	b := alertRow(func(r *repo.DefenseServerRow) {
		r.ServerName, r.BreakerTrips, r.RulesRejected = "bbb", 7, 7
		r.ServerID = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	})
	got := defenseAlerts(alertStuck, []repo.DefenseServerRow{a, b}, nil, alertNow)
	if len(got) != 1 || got[0].Key != "breaker:"+alertDay || got[0].Server != "2 台节点" {
		t.Fatalf("两台同类应合成一条：%+v", got)
	}
	for _, want := range []string{"aaa、bbb", "累计 10 次", "单台最多 7 次"} {
		if !strings.Contains(got[0].Detail, want) {
			t.Errorf("正文应含 %q：%q", want, got[0].Detail)
		}
	}
	// 不同类别各一条：a 只拒收、b 熄火
	a2 := alertRow(func(r *repo.DefenseServerRow) { r.ServerName, r.RulesRejected = "aaa", 1 })
	b2 := alertRow(func(r *repo.DefenseServerRow) {
		r.ServerName, r.Tripped, r.Panics = "bbb", true, 5
		r.ServerID = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	})
	if keys := alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{a2, b2}, nil, alertNow)); strings.Join(keys, "|") != "rejected:"+alertDay+"|tripped:"+alertDay {
		t.Fatalf("不同类别各一条：%v", keys)
	}
	// 50 台：只出一条，名字只列前 alertNamesMax 个
	var many []repo.DefenseServerRow
	for i := 0; i < 50; i++ {
		many = append(many, alertRow(func(r *repo.DefenseServerRow) {
			r.ServerName, r.BreakerTrips, r.RulesRejected = "node-"+strconv.Itoa(i), 1, 1
		}))
	}
	big := defenseAlerts(alertStuck, many, nil, alertNow)
	if len(big) != 1 || big[0].Server != "50 台节点" || !strings.Contains(big[0].Detail, "等 50 台") || strings.Contains(big[0].Detail, "node-"+strconv.Itoa(alertNamesMax)+"、") {
		t.Fatalf("50 台应只出一条且名字被截断：%+v", big)
	}
	if n := len([]rune(big[0].Detail)); n > 300 {
		t.Errorf("正文 %d 字超过 Telegram 的 300 字上限", n)
	}
}

// 前 24 小时一条事件都没有：只要上一小时到绝对下限就报，说明里不出现「倍」。
func TestSurgeAlertZeroBaseline(t *testing.T) {
	last := alertNow.Truncate(time.Hour).Add(-time.Hour)
	var rows []repo.DefenseHourRow
	for i := 1; i <= 6; i++ {
		rows = append(rows, repo.DefenseHourRow{Hour: last.Add(-time.Duration(i) * time.Hour), Events: 0})
	}
	rows = append(rows, repo.DefenseHourRow{Hour: last, Events: surgeMinEvents})
	a, ok := surgeAlert(rows, alertNow)
	if !ok {
		t.Fatal("零基线时到绝对下限应报")
	}
	if !strings.Contains(a.Detail, "几乎没有事件") || strings.Contains(a.Detail, "倍") {
		t.Fatalf("零基线不该算倍数：%q", a.Detail)
	}
	rows[len(rows)-1].Events = surgeMinEvents - 1
	if _, ok := surgeAlert(rows, alertNow); ok {
		t.Fatal("不到绝对下限不报")
	}
}

// seedStuckBundle 写一份「第 seq 版、10 分钟前签发」的规则包：上报里版本比它旧的节点算卡在旧包，断路器与拒收才会告警。
func seedStuckBundle(t *testing.T, ctx context.Context, svc *Service, seq int64, now time.Time) {
	t.Helper()
	if ok, err := svc.repo.SaveDefenseBundle(ctx, repo.DefenseBundleRow{
		Seq: seq, ContentHash: []byte{1}, Bundle: []byte{1}, Signature: []byte{1}, KeyID: "k", IssuedAt: now.Add(-10 * time.Minute), PolicyMode: "off", Notes: "[]",
	}); err != nil || !ok {
		t.Fatalf("写规则包：%v %v", ok, err)
	}
}

// 一条发送失败：其他照发，返回第一个错误，Sent 只数成功的（端到端版本在 TestEvaluateDefenseAlertsPG 末尾）。
func TestDefenseAlertsFailureIsolated(t *testing.T) {
	sender := &recordingSender{failOn: "breaker:" + alertDay}
	rows := []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected, r.Tripped = 1, 2, true })}
	alerts := defenseAlerts(alertStuck, rows, nil, alertNow)
	if len(alerts) != 3 {
		t.Fatalf("应有三条：%+v", alerts)
	}
	var first error
	sent := 0
	for _, a := range alerts {
		ok, err := sender.NotifyAdminsDefense(context.Background(), a)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if ok {
			sent++
		}
	}
	if first == nil || sent != 2 || len(sender.order) != 3 {
		t.Fatalf("first=%v sent=%d order=%v", first, sent, sender.order)
	}
}

// 一条发送失败：其他照发、返回第一个错误、Sent 只数成功的；再失败的那条下一轮还会重试（键没被写成成功）。
func TestEvaluateDefenseAlertsPartialFailurePG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := svc.now().UTC()
	clockAt(svc, now)
	seedStuckBundle(t, ctx, svc, 1, now)
	rep := DefenseReport{
		BootID: "boot-fail", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Stats: DefenseStats{Mode: "enforce", BreakerTrips: 1, RulesRejected: 2, Tripped: true},
	}
	if err := svc.IngestDefense(ctx, server, rep); err != nil {
		t.Fatal(err)
	}
	svc.UseDefenseAlerts(&recordingSender{failOn: "breaker:" + now.Format("20060102")})
	res, err := svc.EvaluateDefenseAlerts(ctx)
	if err == nil || res.Raised != 3 || res.Sent != 2 {
		t.Fatalf("一条失败时其余照发：%+v %v", res, err)
	}
}

// 同一次启动里累计数增加：键不变（只刷新同一条告警的次数与正文），不再一个累计数一条。
func TestDefenseAlertKeyIgnoresCounters(t *testing.T) {
	at := func(trips, rejected int64) []string {
		return alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected = trips, rejected })}, nil, alertNow))
	}
	if a, b := strings.Join(at(2, 5), "|"), strings.Join(at(2000, 2005), "|"); a != b {
		t.Fatalf("累计数变了键不该变：%s vs %s", a, b)
	}
}

// 断路器与拒收告警只算此刻仍卡在旧包的节点：累计数 > 0 但已用上最新包、宽限内、没有包时都不起条；熄火不受影响。
func TestDefenseAlertsBreakerOnlyWhenStuck(t *testing.T) {
	both := alertRow(func(r *repo.DefenseServerRow) { r.BreakerTrips, r.RulesRejected, r.Tripped, r.Panics = 3, 5, true, 1 })
	for name, b := range map[string]bundleHead{
		"caught up":    {Seq: 7, IssuedAt: alertNow.Add(-time.Hour), Known: true},
		"within grace": {Seq: 8, IssuedAt: both.ReportedAt.Add(-bundleGrace), Known: true},
		"no bundle":    {},
	} {
		if keys := alertKeys(defenseAlerts(b, []repo.DefenseServerRow{both}, nil, alertNow)); strings.Join(keys, "|") != "tripped:"+alertDay {
			t.Errorf("%s：只该剩熄火，得 %v", name, keys)
		}
	}
	if keys := alertKeys(defenseAlerts(alertStuck, []repo.DefenseServerRow{both}, nil, alertNow)); strings.Join(keys, "|") != "breaker:"+alertDay+"|rejected:"+alertDay+"|tripped:"+alertDay {
		t.Errorf("卡住时三类都在，得 %v", keys)
	}
}
