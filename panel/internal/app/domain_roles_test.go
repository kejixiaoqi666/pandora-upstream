package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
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

type fakeRoleSubs struct{ urls []string }

func (f *fakeRoleSubs) DomainBaseURLs(context.Context) []string { return f.urls }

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

	// 登记了订阅域名：订阅类只有它们（加 DoH），官网域名不再算订阅
	d = newDomainRoles(st, &fakeRoleSubs{urls: []string{"https://sub.example.test"}}, "")
	h = d.build(ctx)
	if _, ok := h.Subscription["www.example.test"]; ok || len(h.Subscription) != 1 {
		t.Errorf("订阅类：%v", h.Subscription)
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
