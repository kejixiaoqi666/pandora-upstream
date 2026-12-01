package service

// 防御开关（defense_settings.go）与总览（defense_overview.go）的 PostgreSQL 集成测试。

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// newDefenseSettingsEnv 建带真审计服务的 service（跑在回滚事务里），并以一个新建的管理员身份操作。
func newDefenseSettingsEnv(t *testing.T) (*Service, *trafficEnv, context.Context, uuid.UUID) {
	t.Helper()
	e, ctx := newTrafficEnv(t)
	svc := e.svc
	var admin uuid.UUID
	if err := e.row(ctx, `INSERT INTO users (email) VALUES (?) RETURNING id`, poolRandName(t, "defadmin")+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	ctx = authn.With(ctx, authn.Principal{UserID: admin, Audience: authn.AudienceAdmin})
	return svc, e, ctx, admin
}

// 迁移种下的一行：节点防御缺省关（总开关 off，用户 2026-11-30 定，迁移 00180），各级的档位保留原缺省，
// 管理员打开总开关后就是 L2 强制、L3 到 L5 只观察；版号从 1 开始。
func TestDefenseSettingsDefaultsPG(t *testing.T) {
	svc, _, ctx, _ := newDefenseSettingsEnv(t)
	got, err := svc.DefenseSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != DefenseModeOff || got.Level2 != "enforce" || got.Level3 != "monitor" || got.Level4 != "monitor" || got.Level5 != "monitor" || got.RowRevision != 1 || got.GroupRevision != 0 || got.Revision < 1 {
		t.Fatalf("缺省值不对：%+v", got)
	}
}

// 修改：修订号加一、记操作人、写审计（带前后值）；内容没变不推进修订号也不写审计。
func TestUpdateDefenseSettingsPG(t *testing.T) {
	svc, e, ctx, admin := newDefenseSettingsEnv(t)
	in := DefenseSettingsInput{Mode: "enforce", Level2: "enforce", Level3: "enforce", Level4: "off", Level5: "monitor", Note: "把 L3 也切到强制执行，观察一天"}
	got, err := svc.UpdateDefenseSettings(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// Revision 是下发修订号（全局与各池覆盖共用的只增序列，首个值是迁移时发的 1，第一次改后必然更大）；RowRevision 才是「第 N 版」
	if got.RowRevision != 2 || got.Revision <= 1 || got.Level3 != "enforce" || got.Level4 != "off" || got.Note != in.Note || got.UpdatedBy == nil || *got.UpdatedBy != admin {
		t.Fatalf("保存结果不对：%+v", got)
	}
	var n int64
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefenseSettingsUpdate, admin).Scan(&n); err != nil || n != 1 {
		t.Fatalf("应写 1 条审计：%d %v", n, err)
	}
	var data string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ?`, ActionDefenseSettingsUpdate).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"revision": 2`, `"push_revision": ` + strconv.FormatInt(got.Revision, 10), `"level3": "monitor"`, `"level3": "enforce"`, `"reason": "把 L3 也切到强制执行，观察一天"`} {
		if !contains(data, want) {
			t.Fatalf("审计数据缺 %s：%s", want, data)
		}
	}

	same, err := svc.UpdateDefenseSettings(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if same.Revision != got.Revision || same.RowRevision != 2 {
		t.Fatalf("内容没变不该推进修订号，得 %+v", same)
	}
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionDefenseSettingsUpdate).Scan(&n); err != nil || n != 1 {
		t.Fatalf("内容没变不该再写审计：%d %v", n, err)
	}

	in.Level2 = "off"
	third, err := svc.UpdateDefenseSettings(ctx, in)
	if err != nil || third.RowRevision != 3 || third.Revision <= got.Revision {
		t.Fatalf("再改一次应是第 3 版、下发修订号继续变大：%+v %v", third, err)
	}
}

// 取值不合法：整份拒绝（422，带字段名），库里不变。
func TestUpdateDefenseSettingsRejectsInvalidPG(t *testing.T) {
	svc, _, ctx, _ := newDefenseSettingsEnv(t)
	bad := DefenseSettingsInput{Mode: "on", Level2: "enforce", Level3: "", Level4: "ENFORCE", Level5: "monitor", Note: "x"}
	before, err := svc.DefenseSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.UpdateDefenseSettings(ctx, bad)
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
		t.Fatalf("应 422：%v", err)
	}
	for _, f := range []string{"mode", "level3", "level4"} {
		if ee.Fields[f] == "" {
			t.Errorf("字段 %s 应有错误：%v", f, ee.Fields)
		}
	}
	if ee.Fields["level2"] != "" || ee.Fields["level5"] != "" || ee.Fields["note"] != "" {
		t.Errorf("合法字段不该报错：%v", ee.Fields)
	}
	got, _ := svc.DefenseSettings(ctx)
	if got.Revision != before.Revision || got.RowRevision != 1 || got.Mode != before.Mode {
		t.Fatalf("被拒的修改不该动库：%+v", got)
	}
}

// 原因选填（11-10 起）：超过 200 字拒绝，整份不动；空白串接受并存成空；前后空格会去掉，200 字（按字符）正好可以。
func TestUpdateDefenseSettingsNoteLengthPG(t *testing.T) {
	svc, _, ctx, _ := newDefenseSettingsEnv(t)
	ok := func(note string) DefenseSettingsInput {
		return DefenseSettingsInput{Mode: "enforce", Level2: "enforce", Level3: "enforce", Level4: "monitor", Level5: "monitor", Note: note}
	}
	_, err := svc.UpdateDefenseSettings(ctx, ok(strings.Repeat("改", 201)))
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed || ee.Fields["note"] == "" {
		t.Fatalf("超长原因应 422 并指出 note：%v", err)
	}
	if got, _ := svc.DefenseSettings(ctx); got.RowRevision != 1 {
		t.Fatalf("被拒的修改不该动库：%+v", got)
	}

	// 只有空白：接受，原因存成空串
	got, err := svc.UpdateDefenseSettings(ctx, ok(" \t\n "))
	if err != nil {
		t.Fatal(err)
	}
	if got.Note != "" || got.RowRevision != 2 {
		t.Fatalf("空白原因应接受并存空：%+v", got)
	}

	// 正好 200 个字（600 字节）可以，前后空白会被去掉
	got, err = svc.UpdateDefenseSettings(ctx, DefenseSettingsInput{Mode: "enforce", Level2: "enforce", Level3: "enforce", Level4: "monitor", Level5: "enforce", Note: "  " + strings.Repeat("改", 200) + "  "})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(got.Note) != 200 || strings.HasPrefix(got.Note, " ") || got.RowRevision != 3 {
		t.Fatalf("200 字应接受且去掉空白：%d %q", utf8.RuneCountInString(got.Note), got.Note)
	}
}

// 总览：已认证来源不进来源排行（只计数），UDP 观察单列，IPv6 带 /64 标注由 handler 做；
// 场景名按编号映射，未知编号不崩。
func TestDefenseOverviewPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := svc.now()
	mk := func(src string, scen int, count uint32, level int, auth, udp bool, seq uint64) DefenseBucket {
		return DefenseBucket{Source: netip.MustParseAddr(src), Scenario: scen, Count: count, Inbound: "n1",
			FirstAt: now.Add(-50 * time.Second), LastAt: now.Add(-10 * time.Second), Level: level, Authenticated: auth, ObserveOnly: udp}
	}
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Stats: DefenseStats{Mode: "enforce", EffectiveLevels: "L2=enforce,L3=monitor,L4=monitor,L5=monitor", AppliedSettingsRevision: 1, TrackedSources: 5},
		Buckets: []DefenseBucket{
			mk("203.0.113.10", 6, 50, 3, false, false, 1), // 扫描器：认证失败 50 次，L3
			mk("203.0.113.10", 2, 10, 3, false, false, 1),
			mk("203.0.113.11", 1, 8, 2, false, false, 1),  // L2
			mk("203.0.113.12", 6, 2, 1, false, false, 1),  // L1
			mk("198.51.100.9", 6, 3, 0, true, false, 1),   // 认证成功过的来源：不进排行
			mk("192.0.2.77", 6, 4, 0, false, true, 1),     // UDP 观察
			mk("203.0.113.13", 20, 1, 0, false, false, 1), // 库允许但面板还不认识的场景编号（节点比面板新）
		}}
	if err := svc.IngestDefense(ctx, server, r); err != nil {
		t.Fatal(err)
	}
	v, err := svc.DefenseOverview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if v.WindowHours != 24 {
		t.Fatalf("窗口小时数 %d", v.WindowHours)
	}
	if v.Totals.Events != 78 || v.Totals.Sources != 6 {
		t.Fatalf("总量不对（应 78 次 / 6 个来源）：%+v", v.Totals)
	}
	if v.Totals.AuthenticatedSources != 1 || v.Totals.AuthenticatedEvents != 3 || v.Totals.ObserveOnlyEvents != 4 {
		t.Fatalf("认证与 UDP 观察单列不对：%+v", v.Totals)
	}
	if v.Totals.Level3 != 1 || v.Totals.Level2 != 1 || v.Totals.Level1 != 1 {
		t.Fatalf("按级别的来源数不对（L3/L2/L1 各 1，认证来源不计）：%+v", v.Totals)
	}
	if len(v.Sources) == 0 || v.Sources[0].Source != "203.0.113.10" || v.Sources[0].Events != 60 || v.Sources[0].MaxLevel != 3 {
		t.Fatalf("排行第一应是 203.0.113.10：%+v", v.Sources)
	}
	for _, s := range v.Sources {
		if s.Source == "198.51.100.9" {
			t.Fatal("认证成功过的来源不该出现在来源排行里")
		}
	}
	if len(v.Sources[0].Scenarios) != 2 || v.Sources[0].Scenarios[0] != "tls_garbage" || v.Sources[0].Scenarios[1] != "auth_fail" {
		t.Fatalf("场景名映射不对：%v", v.Sources[0].Scenarios)
	}
	// 还没有 ASN 数据：来源都是 unknown，状态块在、未加载
	if v.Sources[0].Class.Kind != ipintel.KindUnknown || v.Intel == nil || v.Intel.Loaded {
		t.Fatalf("没有数据集时应是 unknown 且状态为未加载：%+v %+v", v.Sources[0].Class, v.Intel)
	}
	// 拉到数据之后，同一批来源按 ASN 归类（203.0.113.0/24 记在阿里云名下）
	e.loadIntel(t,
		"10.0.0.0\t10.0.255.255\t64000\tUS\tA\n10.1.0.0\t10.1.255.255\t64001\tUS\tB\n10.2.0.0\t10.2.255.255\t64002\tUS\tC\n10.3.0.0\t10.3.255.255\t64003\tUS\tD\n"+
			"203.0.113.0\t203.0.113.255\t64999\tCN\tALIBABA-CN-NET Hangzhou\n2001:db8::\t2001:db8::ffff\t65000\tDE\tV6\n")
	if v, err = svc.DefenseOverview(ctx, 24); err != nil {
		t.Fatal(err)
	}
	c := v.Sources[0].Class
	if c.Kind != ipintel.KindDatacenter || c.Confidence != ipintel.ConfHigh || !c.Domestic || c.ASN != 64999 || v.Intel == nil || !v.Intel.Loaded {
		t.Fatalf("拉到数据后应归为国内机房：%+v %+v", c, v.Intel)
	}
	var unknown bool
	for _, sc := range v.Scenarios {
		unknown = unknown || sc.Name == "scenario_20"
	}
	if !unknown {
		t.Fatalf("未知场景编号应显示为 scenario_20：%+v", v.Scenarios)
	}
	if len(v.Hours) != 1 || v.Hours[0].Events != 78 {
		t.Fatalf("小时序列不对：%+v", v.Hours)
	}
	if len(v.Servers) != 1 || v.Servers[0].Mode != "enforce" || v.Servers[0].AppliedRevision != 1 ||
		v.Servers[0].EffectiveLevels != "L2=enforce,L3=monitor,L4=monitor,L5=monitor" || v.Servers[0].TrackedSources != 5 {
		t.Fatalf("服务器状态不对：%+v", v.Servers)
	}

	// 窗口外的数据不计入：把小时汇总挪到 3 天前，24 小时窗口里应为空，72 小时窗口里还在。
	e.mustExec(t, ctx, `UPDATE node_defense_hourly SET hour_start = ? WHERE server_id = ?`, now.AddDate(0, 0, -2).Truncate(time.Hour), server)
	if v, _ = svc.DefenseOverview(ctx, 24); v.Totals.Events != 0 || len(v.Sources) != 0 {
		t.Fatalf("24 小时窗口应空：%+v", v.Totals)
	}
	if v, _ = svc.DefenseOverview(ctx, 72); v.Totals.Events != 78 {
		t.Fatalf("72 小时窗口应有数据：%+v", v.Totals)
	}
	// 窗口参数夹取：0 取缺省，超限取上限。
	if v, _ = svc.DefenseOverview(ctx, 0); v.WindowHours != DefenseOverviewDefaultHours {
		t.Fatalf("hours=0 应取缺省：%d", v.WindowHours)
	}
	// 上限是小时汇总的保留天数（数据保留设置，没接上按缺省 30 天）
	if v, _ = svc.DefenseOverview(ctx, 1_000_000); v.WindowHours != 30*24 || v.MaxWindowHours != 30*24 {
		t.Fatalf("超限应取上限：窗口 %d，上限 %d", v.WindowHours, v.MaxWindowHours)
	}
	// 后台把小时统计改成留 90 天：上限跟着变，90 天窗口不再被夹到 30 天
	ret := settingssvc.DefaultRetention()
	ret.Days[settingssvc.RetentionDefenseHourly] = 90
	svc.UseRetention(overviewRetention{ret})
	if v, _ = svc.DefenseOverview(ctx, 90*24); v.WindowHours != 90*24 || v.MaxWindowHours != 90*24 {
		t.Fatalf("留 90 天时窗口 %d、上限 %d，应都是 2160", v.WindowHours, v.MaxWindowHours)
	}
}

// overviewRetention 是固定的数据保留设置（总览窗口上限的用例用）。
type overviewRetention struct{ r settingssvc.Retention }

func (f overviewRetention) Retention(context.Context) (settingssvc.Retention, error) { return f.r, nil }

// 没有任何数据时：列表是空切片而不是 nil（前端依赖），状态为空。
func TestDefenseOverviewEmptyPG(t *testing.T) {
	svc, _, ctx, _ := newDefenseSettingsEnv(t)
	v, err := svc.DefenseOverview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if v.Totals.Events != 0 || len(v.Sources) != 0 || len(v.Scenarios) != 0 || len(v.Hours) != 0 {
		t.Fatalf("空库应全空：%+v", v)
	}
}

// 开关真改了（提交后）才推进配置纪元，会话管理器据此给在线节点下发；没变不推进。
func TestUpdateDefenseSettingsBumpsConfigEpochPG(t *testing.T) {
	e, ctx := newDefenseEnvCommitted(t)
	t.Cleanup(func() { // 真提交会改动全局唯一的开关行，还原成迁移种下的值
		err := e.exec(context.Background(), `UPDATE node_defense_settings SET mode='off', level2='enforce', level3='monitor', level4='monitor', level5='monitor', revision=1, updated_by=NULL, note=''`)
		if err != nil {
			t.Errorf("还原防御开关: %v", err)
		}
	})
	cur, err := e.svc.DefenseSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	same := DefenseSettingsInput{Mode: cur.Mode, Level2: cur.Level2, Level3: cur.Level3, Level4: cur.Level4, Level5: cur.Level5, Note: "没打算改"}

	before := e.nodes.configBumps.Load()
	if _, err := e.svc.UpdateDefenseSettings(ctx, same); err != nil {
		t.Fatal(err)
	}
	if got := e.nodes.configBumps.Load(); got != before {
		t.Fatalf("没变化不该推进配置纪元：%d→%d", before, got)
	}

	next := same
	next.Level3 = "enforce"
	if cur.Level3 == "enforce" {
		next.Level3 = "off"
	}
	if _, err := e.svc.UpdateDefenseSettings(ctx, next); err != nil {
		t.Fatal(err)
	}
	if got := e.nodes.configBumps.Load(); got != before+1 {
		t.Fatalf("改了开关应推进一次配置纪元：%d→%d", before, got)
	}
}
