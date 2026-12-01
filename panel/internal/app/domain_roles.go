package app

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
)

// 域名分工的主机表：官网域名来自 settings 的主域名（含改域名后 30 天内的旧地址与配置值），通信域名来自 settings，
// 订阅域名来自订阅域名分组（有零售链接回落到官网域名时——一个都没登记、缺省组没有域名、分给用户组的组没有域名——
// 订阅类也认官网域名），配置的私有 DoH 域名也算订阅类，
// 支付域名来自支付回调地址前缀（没设时回调走官网域名，所以支付类也认官网域名）。
// 进程内快照 domainRolesTTL，同一刻只有一个请求去重算，别的先用旧表；订阅域名分组保存提交后立刻作废（invalidate，
// 由 subscription 的 OnDomainsChanged 调），官网、通信、支付域名改完最多 domainRolesTTL 生效。

const domainRolesTTL = 5 * time.Second

type roleSettings interface {
	SiteURLAliases(ctx context.Context) []string
	NodeURL(ctx context.Context) string
	PaymentCallback(ctx context.Context) (settingssvc.PaymentCallback, error)
}

type roleSubscriptions interface {
	DomainBaseURLs(ctx context.Context) []string
	LinksFallBackToSite(ctx context.Context) bool
}

type domainRoles struct {
	settings roleSettings
	subs     roleSubscriptions
	dohBase  string
	now      func() time.Time

	mu   sync.Mutex
	snap atomic.Pointer[rolesSnap]
	// gen 每次作废加一；重算开始时记下，作废期间算出来的旧表不当新鲜的用
	gen atomic.Uint64
}

type rolesSnap struct {
	hosts *domainrole.Hosts
	exp   time.Time
	gen   uint64
}

// invalidate 让主机表立刻作废：下一个请求等重算，不再先用旧表。
func (d *domainRoles) invalidate() {
	d.gen.Add(1)
	d.snap.Store(nil)
}

func (d *domainRoles) fresh(s *rolesSnap, now time.Time) bool {
	return s != nil && s.gen == d.gen.Load() && now.Before(s.exp)
}

func newDomainRoles(s roleSettings, subs roleSubscriptions, dohBase string) *domainRoles {
	return &domainRoles{settings: s, subs: subs, dohBase: dohBase, now: time.Now}
}

// hosts 返回当前的主机表，给 domainrole.Middleware 用。
func (d *domainRoles) hosts(c *gin.Context) *domainrole.Hosts {
	now := d.now()
	if s := d.snap.Load(); d.fresh(s, now) {
		return s.hosts
	}
	if !d.mu.TryLock() {
		if s := d.snap.Load(); s != nil {
			return s.hosts // 别的请求正在重算（只是过期，不是作废），先用旧表
		}
		d.mu.Lock()
	}
	defer d.mu.Unlock()
	if s := d.snap.Load(); d.fresh(s, now) {
		return s.hosts
	}
	gen := d.gen.Load()
	h := d.build(c.Request.Context())
	d.snap.Store(&rolesSnap{hosts: h, exp: now.Add(domainRolesTTL), gen: gen})
	return h
}

func (d *domainRoles) build(ctx context.Context) *domainrole.Hosts {
	site := domainrole.Set(d.settings.SiteURLAliases(ctx)...)
	sub := domainrole.Set(d.subs.DomainBaseURLs(ctx)...)
	if len(sub) == 0 || d.subs.LinksFallBackToSite(ctx) {
		for h := range domainrole.Set(d.settings.SiteURLAliases(ctx)...) {
			sub[h] = struct{}{}
		}
	}
	if h := domainrole.HostOf(d.dohBase); h != "" {
		sub[h] = struct{}{}
	}
	pay := domainrole.Set()
	if cb, err := d.settings.PaymentCallback(ctx); err == nil {
		pay = domainrole.Set(cb.NotifyBaseURL)
	}
	if len(pay) == 0 {
		pay = domainrole.Set(d.settings.SiteURLAliases(ctx)...)
	}
	return &domainrole.Hosts{Site: site, Subscription: sub, Node: domainrole.Set(d.settings.NodeURL(ctx)), Payment: pay}
}
