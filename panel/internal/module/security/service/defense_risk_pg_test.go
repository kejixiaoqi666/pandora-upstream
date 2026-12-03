package service

// 「封国内机房」手动开启的四级风险，与「自己的机器」标记（不是豁免）。

import (
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestDefenseRiskLevelsAndOwnSourcesPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	now := svc.now()
	risk := func() RiskLevel {
		t.Helper()
		rep, err := svc.DomesticDatacenterReplay(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rep.Risk
	}

	// 没开始观察：警告
	if r := risk(); r != RiskWarning {
		t.Fatalf("没开始观察应是警告，got %d", r)
	}
	// 观察满 30 天、没有来源：可以启用
	e.mustExec(t, ctx, `INSERT INTO node_defense_observation (id, started_at) VALUES (true, ?)`, now.AddDate(0, 0, -40))
	if r := risk(); r != RiskOK {
		t.Fatalf("门禁全过应是 1 级，got %d", r)
	}
	// 中把握的来源：封国内机房不封它，等级不变
	seedAuth(t, svc, ctx, "100.64.1.2", "datacenter", "medium", true, now.Add(-2*time.Hour))
	if r := risk(); r != RiskOK {
		t.Fatalf("中把握的来源不在封禁范围里，不该抬高等级，got %d", r)
	}
	// 高把握的来源认证成功过、没人登记（不再有自动豁免）→ 危险
	seedAuth(t, svc, ctx, "100.64.1.1", "datacenter", "high", true, now.Add(-time.Hour))
	if r := risk(); r != RiskDanger {
		t.Fatalf("高把握又没登记应是危险，got %d", r)
	}

	// 把高把握那个标成自己的机器：不再推高等级，回放里单独计数，不是豁免
	own, err := svc.CreateOwnSource(ctx, "100.64.1.1", "自家中转")
	if err != nil {
		t.Fatal(err)
	}
	rep, _ := svc.DomesticDatacenterReplay(ctx)
	if rep.Risk != RiskOK || rep.OwnMarked != 1 || rep.Uncovered != 1 || rep.HighUncovered != 0 {
		t.Fatalf("标记后：%+v", rep)
	}
	for _, s := range rep.DomesticSources {
		if s.Source == "100.64.1.1" && (!s.Own || s.Exemption != "" || s.OwnID != own.ID) {
			t.Fatalf("标记的来源应显示为自己的机器、没有豁免：%+v", s)
		}
	}
	// 标记不是豁免：封禁候选照样保留
	if kept, _, err := svc.FilterDenyPrefixes(ctx, []netip.Prefix{netip.MustParsePrefix("100.64.1.1/32")}); err != nil || len(kept) != 1 {
		t.Fatalf("标记不该挡封禁：%v %v", kept, err)
	}
	// 重复标记 422；太宽 422；取消标记后又回到危险
	if f := exFields(t, errOf(svc.CreateOwnSource(ctx, "100.64.1.1/32", ""))); f["prefix"] == "" {
		t.Fatal("重复标记应 422")
	}
	// 文案按标记说（假后端 defense-exempt.ts 的 ownPrefixMsg 同句）
	if f := exFields(t, errOf(svc.CreateOwnSource(ctx, "100.0.0.0/8", ""))); f["prefix"] != "IPv4 网段不能比 /16 更宽" {
		t.Fatalf("太宽应 422：%q", f["prefix"])
	}
	if err := svc.DeleteOwnSource(ctx, own.ID, "不是我们的"); err != nil {
		t.Fatal(err)
	}
	if r := risk(); r != RiskDanger {
		t.Fatalf("取消标记后应回到危险，got %d", r)
	}
	if err := svc.DeleteOwnSource(ctx, own.ID, ""); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("取消不存在的标记应 404：%v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action IN (?, ?)`, ActionDefenseOwnCreate, ActionDefenseOwnDelete); n != 2 {
		t.Fatalf("一次标记、一次取消应各写审计：%d", n)
	}
}

// 按风险等级确认：1 级直接过；等级对不上 409；警告及以上要原因；危险还要确认语。
func TestCheckEnforceAck(t *testing.T) {
	cases := []struct {
		name  string
		level RiskLevel
		ack   EnforceAck
		note  string
		code  errs.Code
		field string
	}{
		{"1 级不要确认", RiskOK, EnforceAck{}, "", "", ""},
		{"3 级要确认等级", RiskWarning, EnforceAck{}, "等不及了", errs.Conflict, ""},
		{"3 级要原因", RiskWarning, EnforceAck{Level: RiskWarning}, " ", errs.ValidationFailed, "note"},
		{"3 级有原因通过", RiskWarning, EnforceAck{Level: RiskWarning}, "等不及了", "", ""},
		{"4 级要确认语", RiskDanger, EnforceAck{Level: RiskDanger}, "原因", errs.ValidationFailed, "confirm_text"},
		{"4 级全齐通过", RiskDanger, EnforceAck{Level: RiskDanger, ConfirmText: " 确认开启 "}, "原因", "", ""},
		{"看到的是 3 级、实际 4 级", RiskDanger, EnforceAck{Level: RiskWarning, ConfirmText: "确认开启"}, "原因", errs.Conflict, ""},
	}
	for _, c := range cases {
		err := checkEnforceAck(c.level, c.ack, c.note)
		if c.code == "" {
			if err != nil {
				t.Fatalf("%s：%v", c.name, err)
			}
			continue
		}
		ae := errs.As(err)
		if ae == nil || ae.Code != c.code || (c.field != "" && ae.Fields[c.field] == "") {
			t.Fatalf("%s：%v", c.name, err)
		}
	}
}
