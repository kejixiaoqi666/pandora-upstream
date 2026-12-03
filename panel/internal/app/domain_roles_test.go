package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
)

type fakeRoleSettings struct {
	site, node []string
	payBase    string
}

func (f *fakeRoleSettings) SiteURLAliases(context.Context) []string { return f.site }
func (f *fakeRoleSettings) NodeURL(context.Context) string          { return f.node[0] }
func (f *fakeRoleSettings) PaymentCallback(context.Context) (settingssvc.PaymentCallback, error) {
	return settingssvc.PaymentCallback{NotifyBaseURL: f.payBase}, nil
}

type fakeRoleSubs struct {
	urls     []string
	fallback bool
}

func (f *fakeRoleSubs) DomainBaseURLs(context.Context) []string  { return f.urls }
func (f *fakeRoleSubs) LinksFallBackToSite(context.Context) bool { return f.fallback }

func TestDomainRolesBuild(t *testing.T) {
	ctx := context.Background()
	st := &fakeRoleSettings{site: []string{"https://www.example.test/", "https://old.example.test/"}, node: []string{"https://node.example.test"}}

	// 订阅没登记：订阅类沿用官网域名，DoH 域名也算订阅类
	d := newDomainRoles(st, &fakeRoleSubs{}, "https://doh.example.test:2096")
	h := d.build(ctx)
	for _, host := range []string{"www.example.test", "old.example.test", "doh.example.test"} {
		if _, ok := h.Subscription[host]; !ok {
			t.Errorf("订阅类缺 %s", host)
		}
	}
	if _, ok := h.Node["node.example.test"]; !ok || len(h.Node) != 1 {
		t.Errorf("通信类：%v", h.Node)
	}
	// 支付回调前缀没设：支付类沿用官网域名
	for _, host := range []string{"www.example.test", "old.example.test"} {
		if _, ok := h.Payment[host]; !ok {
			t.Errorf("支付类缺 %s", host)
		}
	}
	// 设了回调前缀：支付类只有它的主机，官网域名不再算
	st.payBase = "https://pay.example.test"
	h = newDomainRoles(st, &fakeRoleSubs{}, "").build(ctx)
	if _, ok := h.Payment["pay.example.test"]; !ok || len(h.Payment) != 1 {
		t.Errorf("支付类：%v", h.Payment)
	}
	st.payBase = ""

	// 登记了订阅域名、零售链接都不回落：订阅类只有它们（加 DoH），官网域名不再算订阅
	d = newDomainRoles(st, &fakeRoleSubs{urls: []string{"https://sub.example.test"}}, "")
	h = d.build(ctx)
	if _, ok := h.Subscription["www.example.test"]; ok || len(h.Subscription) != 1 {
		t.Errorf("订阅类：%v", h.Subscription)
	}
	// 只登记了分销域名（缺省组没有域名）：零售链接仍是官网域名，官网域名也要能拉订阅
	h = newDomainRoles(st, &fakeRoleSubs{urls: []string{"https://rs.example.test"}, fallback: true}, "").build(ctx)
	for _, host := range []string{"rs.example.test", "www.example.test", "old.example.test"} {
		if _, ok := h.Subscription[host]; !ok {
			t.Errorf("有回落时订阅类缺 %s：%v", host, h.Subscription)
		}
	}
	if !h.Allow(domainrole.Subscription, "www.example.test:443") {
		t.Error("有回落时官网域名上的订阅拉取不该被拒")
	}
}

func TestDomainRolesSnapshotRefreshes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := &fakeRoleSettings{site: []string{"https://www.example.test/"}, node: []string{"https://www.example.test"}}
	d := newDomainRoles(st, &fakeRoleSubs{}, "")
	now := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	h1 := d.hosts(c)
	st.node = []string{"https://node.example.test"}
	if d.hosts(c) != h1 {
		t.Fatal("快照期内不该重算")
	}
	now = now.Add(domainRolesTTL + time.Second)
	h2 := d.hosts(c)
	if h2 == h1 {
		t.Fatal("过期后应重算")
	}
	if _, ok := h2.Node["node.example.test"]; !ok {
		t.Fatal("新的通信域名应生效")
	}
}

// 订阅域名分组保存后（subscription 调 invalidate）主机表立刻重算，不等 domainRolesTTL：
// 防的是后台改完分组后几秒内订阅链接仍按旧表回 404（12-01 dev 上 guard_e2e 的红）。
func TestDomainRolesInvalidateRebuildsAtOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	st := &fakeRoleSettings{site: []string{"https://www.example.test/"}, node: []string{"https://www.example.test"}}
	subs := &fakeRoleSubs{urls: []string{"https://rs.example.test"}}
	d := newDomainRoles(st, subs, "")
	now := time.Date(2026, 12, 1, 1, 3, 34, 0, time.UTC)
	d.now = func() time.Time { return now }
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	if d.hosts(c).Allow(domainrole.Subscription, "www.example.test") {
		t.Fatal("只登记了订阅域名、没有回落时官网域名不该能拉订阅")
	}
	// 后台把分组恢复成「没有登记域名」，保存后作废；同一时刻（TTL 内）再取就该是新表
	subs.urls = nil
	d.invalidate()
	if !d.hosts(c).Allow(domainrole.Subscription, "www.example.test") {
		t.Fatal("作废后应立刻按新分组重算，官网域名应能拉订阅")
	}
}
