package service

// 分销中心的读与换链接：没配分销专用组时不许开、列表不给链接；配了以后链接出在分销域名上；
// 按链接认得出自己的分销订阅、认不出别人的；换链接后旧链接认不出、新链接认得出。

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestResellerReadsAndRotate(t *testing.T) {
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	owner, other := newUser(t, de.env, ctx), newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	open := func(user uuid.UUID, label string) Subscription {
		t.Helper()
		sub, err := de.svc.Provision(ctx, Provision{
			UserID: user, PlanID: planID, PlanVersionID: versionID, Price: monthly(), Label: label,
			Actor: Actor{Kind: ActorSystem}, Reseller: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	a, b := open(owner, "订单 1001"), open(owner, "订单 1002")
	theirs := open(other, "别人的")

	if _, err := de.svc.ResellerUsage(ctx, owner, theirs.ID); err == nil {
		t.Fatal("不得读取其他分销商摘要")
	}
	if d, err := de.svc.ResellerUsage(ctx, owner, a.ID); err != nil || d.FirstUse != nil || len(d.Days) != 0 {
		t.Fatalf("待激活摘要：%+v %v", d, err)
	}
	for _, q := range []string{a.ID.String(), strings.ToUpper(a.ID.String()[28:])} {
		page, e := de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: q})
		if e != nil || page.Total != 1 || page.Items[0].ID != a.ID {
			t.Fatalf("本人按编号查失败: %+v %v", page, e)
		}
		page, e = de.svc.ResellerSubscriptions(ctx, other, ResellerFilter{Q: q})
		if e != nil || page.Total != 0 {
			t.Fatal("编号查询跨属主")
		}
		rows, e := de.svc.AdminFindResellerIDs(adminCtx(ctx, other), q)
		if e != nil || len(rows) != 1 || rows[0].Owner != owner || rows[0].ID != a.ID {
			t.Fatalf("管理员查编号: %+v %v", rows, e)
		}
		if _, e = de.svc.AdminFindResellerIDs(userCtx(ctx, owner), q); e == nil {
			t.Fatal("普通会话不得全局查询")
		}
	}
	if opts, err := de.svc.ResellerPlanChoices(ctx, owner); err != nil || len(opts) != 1 || opts[0].ID != planID {
		t.Fatalf("名下套餐：%+v %v", opts, err)
	}
	if err := de.svc.ResellerReady(ctx); !errors.Is(err, ErrResellerDomainMissing) {
		t.Fatalf("没配分销专用组应不许开，got %v", err)
	}
	page, err := de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 2 || page.Items[0].Link != "" {
		t.Fatalf("没配分销专用组时不给链接: %+v", page)
	}

	// 配上：零售缺省组 + 分销专用组
	if _, err := de.svc.AdminSaveDomainConfig(adminCtx(ctx, uuid.New()), []DomainGroupInput{
		{Name: "缺省", IsDefault: true, Domains: []Domain{{BaseURL: "https://sub.example.test", Weight: 1}}},
		{Name: "分销", IsReseller: true, Domains: []Domain{{BaseURL: "https://r.example.test", Weight: 1}}},
	}); err != nil {
		t.Fatal(err)
	}
	de.svc.extras.snap.Store(nil)
	if err := de.svc.ResellerReady(ctx); err != nil {
		t.Fatalf("配好后应可以开: %v", err)
	}
	page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: "1002"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Items[0].ID != b.ID || page.Items[0].State != "pending" ||
		!strings.HasPrefix(page.Items[0].Link, "https://r.example.test/"+testPrefix+"/") || page.Items[0].TrafficLimit == nil {
		t.Fatalf("按备注搜、链接出在分销域名: %+v", page.Items)
	}
	if page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{State: "live"}); err != nil || page.Total != 0 {
		t.Fatalf("待激活的不算生效: %+v %v", page, err)
	}
	if _, err := de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{State: "bogus"}); err == nil {
		t.Fatal("非法状态应 422")
	}

	linkA := "https://r.example.test/" + testPrefix + "/" + de.tokenOf(t, ctx, a.ID)
	theirLink := "https://r.example.test/" + testPrefix + "/" + de.tokenOf(t, ctx, theirs.ID)
	got, err := de.svc.ResellerResolveLinks(ctx, owner, []string{linkA + ".yaml", theirLink, "nonsense"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[linkA+".yaml"] != a.ID {
		t.Fatalf("只认得出自己的: %+v", got)
	}
	// 搜索框贴整条链接、裸令牌都能搜到那一份；别人的链接搜不到
	for _, q := range []string{linkA, " " + linkA + "?flag=clash ", de.tokenOf(t, ctx, a.ID)} {
		page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: q})
		if err != nil || page.Total != 1 || page.Items[0].ID != a.ID {
			t.Fatalf("按链接搜 %q: %+v %v", q, page.Items, err)
		}
	}
	if page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: theirLink}); err != nil || page.Total != 0 {
		t.Fatalf("别人的链接不该搜到: %+v %v", page.Items, err)
	}

	newLink, err := de.svc.ResellerRotate(ctx, a.ID, owner, Actor{Kind: ActorUser, ID: &owner})
	if err != nil {
		t.Fatalf("换链接: %v", err)
	}
	if newLink == linkA || !strings.HasPrefix(newLink, "https://r.example.test/") {
		t.Fatalf("新链接 %q", newLink)
	}
	got, err = de.svc.ResellerResolveLinks(ctx, owner, []string{linkA, newLink})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[linkA]; ok || got[newLink] != a.ID {
		t.Fatalf("换链接后旧的认不出、新的认得出: %+v", got)
	}
	if page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: linkA}); err != nil || page.Total != 0 {
		t.Fatalf("换链接后旧链接不该搜到: %+v %v", page.Items, err)
	}
	if page, err = de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: newLink}); err != nil || page.Total != 1 || page.Items[0].ID != a.ID {
		t.Fatalf("新链接应搜到: %+v %v", page.Items, err)
	}
	if _, err := de.svc.ResellerRotate(ctx, theirs.ID, owner, Actor{Kind: ActorUser, ID: &owner}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("换别人的应 not found，got %v", err)
	}
	c, err := de.svc.ResellerCountsOf(ctx, owner)
	if err != nil || c.Pending != 2 {
		t.Fatalf("份数: %+v %v", c, err)
	}
}
