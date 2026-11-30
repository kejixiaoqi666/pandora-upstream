package service

// 节点防御迁进 security 之后（2026-11-12 批 4.5b）各路径的 SQL 条数，按生产的装配量：真的 node service 与真的 security service 互为端口。
// 放在 node 的测试里是因为 node 能引用 security（security 的内部测试反过来引用 node 会成环）。
// 与搬家前（182c5fd24，同样的数据、同样的调用）对比，多出的往返写在每一项的注释里。

import (
	"bytes"
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	securityrepo "github.com/aegispanel/aegis/internal/module/security/repo"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// withSecurity 把流量环境里的假防御端口换成真的 security service（与 app 的装配一样互为端口）。
func withSecurity(t *testing.T, e *trafficEnv) *securitysvc.Service {
	t.Helper()
	d := testkit.DB(t)
	audit, err := auditsvc.New(auditrepo.New(d), identMasterKeys(t, 0x01))
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	sec := securitysvc.New(securityrepo.New(d), audit, nil)
	sec.UseTx(tx.NewManager(d))
	sec.UseIPClass(e.svc)
	sec.UseDefenseNodes(e.svc)
	sec.UseDefenseSealer(sealer)
	e.svc.UseDefense(sec)
	return sec
}

// newWiredDefenseEnv 是装了真 security 的流量环境，以一个新建的管理员身份操作。
func newWiredDefenseEnv(t *testing.T) (*securitysvc.Service, *trafficEnv, context.Context) {
	t.Helper()
	e, ctx := newTrafficEnv(t)
	sec := withSecurity(t, e)
	var admin uuid.UUID
	if err := e.row(ctx, `INSERT INTO users (email) VALUES (?) RETURNING id`, poolRandName(t, "defadmin")+"@example.test").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	return sec, e, authn.With(ctx, authn.Principal{UserID: admin, Audience: authn.AudienceAdmin})
}

func TestDefenseStatementCountsPG(t *testing.T) {
	sec, e, ctx := newWiredDefenseEnv(t)
	// 节点防御缺省关（迁移 00180），关着时自动判定读完开关就返回；这里量的是打开以后的语句数
	e.mustExec(t, ctx, `UPDATE node_defense_settings SET mode = 'enforce' WHERE id`)
	server := seedTrafficServer(t, ctx, e)
	// 总览、告警与规则同步只列在役服务器（2026-11-29），种子默认是草稿，这里设成 ready 才量得到按服务器的批量读
	if err := e.row(ctx, `UPDATE servers SET status = 'ready' WHERE id = ? RETURNING id`, server).Scan(&server); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC() // security 用真时钟，上报窗口不能落在它的未来（node 的环境时钟钉在整点后 30 分钟）
	report := securitysvc.DefenseReport{
		BootID: "boot-s", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Stats: securitysvc.DefenseStats{Mode: "monitor", TrackedSources: 7, Tarpitted: 3},
		Buckets: []securitysvc.DefenseBucket{{Source: netip.MustParseAddr("203.0.113.9"), Scenario: 6, Count: 5, Inbound: "n1",
			FirstAt: now.Add(-50 * time.Second), LastAt: now.Add(-10 * time.Second), Level: 2}},
	}
	got := map[string]int64{}
	sqlOf := func(name string, fn func(context.Context) error) {
		t.Helper()
		stats := reqstats.New()
		if err := fn(reqstats.With(ctx, stats)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got[name] = stats.SQLCount()
	}
	// 会话层的三条经 node 转给 security（转接本身不加 SQL）
	sqlOf("ingest", func(c context.Context) error { return e.svc.IngestDefense(c, server, report) })
	sqlOf("settingsFor", func(c context.Context) error { _, err := e.svc.DefenseSettingsFor(c, server); return err })
	sqlOf("publish1", func(c context.Context) error { _, err := sec.PublishDefenseRules(c); return err })
	sqlOf("publish2", func(c context.Context) error { _, err := sec.PublishDefenseRules(c); return err })
	sqlOf("current", func(c context.Context) error { _, _, err := e.svc.CurrentDefenseBundle(c); return err })
	sqlOf("overview", func(c context.Context) error { _, err := sec.DefenseOverview(c, 24); return err })
	sqlOf("rules", func(c context.Context) error { _, err := sec.ListDefenseRules(c); return err })
	sqlOf("rulesOverview", func(c context.Context) error { _, err := sec.DefenseRulesOverview(c); return err })
	sqlOf("exemptions", func(c context.Context) error { _, err := sec.ExemptionOverview(c); return err })
	sqlOf("groups", func(c context.Context) error { _, err := sec.DefenseGroupSettings(c); return err })
	sqlOf("settings", func(c context.Context) error { _, err := sec.DefenseSettings(c); return err })
	sqlOf("userDefense", func(c context.Context) error { sec.UserDefense(c, []string{"203.0.113.9"}); return nil })
	sqlOf("decide", func(c context.Context) error { _, err := sec.DecideDefense(c); return err })
	sqlOf("scanners", func(c context.Context) error { _, err := sec.ScannerSources(c); return err })
	sqlOf("alerts", func(c context.Context) error { _, err := sec.EvaluateDefenseAlerts(c); return err })
	sqlOf("rollup", func(c context.Context) error { _, err := sec.RollupDefenseDaily(c); return err })
	sqlOf("greyStatus", func(c context.Context) error { _, err := sec.GreylistStatus(c); return err })
	// 搬家前（182c5fd24，同样的数据与调用，2026-11-12 量）与现在：不同的只有三项，多出的都是向 node 取服务器 / 权限组事实的往返，
	// 不在心跳上。settingsFor 在建流对齐与开关下发时每台服务器读一次（读服务器挂的池），总览与规则页总览只在后台打开时读。
	// 「自己的机器」标记（80e602c95）之后，豁免总览、误判回放多读一次登记的自家来源（listOwnSources），
	// 下面标「自家来源」的就是它；只在后台与每分钟的发布任务上，不在心跳上。
	// 2026-11-21 去掉 7 天自动豁免：装载豁免不再读认证来源与自家来源，发布少 2 条 SQL（publish1 14、publish2 11）。
	want := map[string]int64{
		"ingest": 3, "current": 1, "rules": 1, "settings": 1,
		"publish1":    14, // 原 16：+2 自家来源，去自动豁免后 −4
		"publish2":    11, // 原 13：+2 自家来源，去自动豁免后 −4
		"exemptions":  3,  // 原 2：+1 自家来源
		"groups":      1,  // 这份数据没有分组覆盖；有覆盖时 +1 向 node 取权限组名（原来连表在同一条里）
		"userDefense": 12, "decide": 3, "scanners": 1, "alerts": 0, "rollup": 1, "greyStatus": 7,
		"settingsFor":   2,  // 原 1：+1 向 node 取这台服务器与它挂的权限组
		"overview":      32, // 原 29：+1 服务器名，+1 服务器与权限组，+1 当前规则包版本（11-29，断路器只报卡在旧包的）（这份数据的入站不是节点 id，不取节点名；是的话再 +1）
		"rulesOverview": 18, // 原 17：+1 服务器名，+2 自家来源，去自动豁免后 −2
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s 发了 %d 条 SQL，期望 %d", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("量的项与期望不一致：%v", got)
	}
}
