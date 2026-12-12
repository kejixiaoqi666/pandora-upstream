package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 按服务器换代理身份：只换此刻在所选服务器名单上的订阅；只在别的服务器上的、过期不在名单的不动；
// dry_run 只统计不改；换完名单里下发的就是新值（旧值不再出现在任何名单里）。
func TestRotateServerProxyIdentitiesPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	pHit := e.dPool(t, ctx, PoolActive)
	pOther := e.dPool(t, ctx, PoolActive)
	sHit := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	sOther := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	nHit := e.dNode(t, ctx, &pHit, sHit, "active", 21001, "hit")
	nOther := e.dNode(t, ctx, &pOther, sOther, "active", 21002, "other")

	vBoth := e.dVersion(t, ctx, nil, nil, pHit, pOther)
	vOther := e.dVersion(t, ctx, nil, nil, pOther)

	// 用户 1 两份订阅都能用被入侵的服务器；用户 2 只能用别的服务器；用户 3 的订阅已过期、不在名单
	u1 := e.dUser(t, ctx, "active", nil)
	a1 := e.dSub(t, ctx, u1, vBoth, subOpts{})
	a2 := e.dSub(t, ctx, u1, vBoth, subOpts{})
	u2 := e.dUser(t, ctx, "active", nil)
	b := e.dSub(t, ctx, u2, vOther, subOpts{})
	u3 := e.dUser(t, ctx, "active", nil)
	c := e.dSub(t, ctx, u3, vBoth, subOpts{Expired: true, PastEnd: true})

	proxyOf := func(id uuid.UUID) uuid.UUID {
		t.Helper()
		var p uuid.UUID
		if err := e.row(ctx, `SELECT proxy_uuid FROM subscriptions WHERE id = ?`, id).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	_, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit, uuid.New()}, false)
	_ = invWantCode(t, err, errs.NotFound)

	dry, err2 := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit}, true)
	if err2 != nil {
		t.Fatal(err2)
	}
	if dry != (ProxyRotation{Nodes: 1, Subscriptions: 2, Users: 1}) {
		t.Fatalf("预览 %+v，期望 1 个节点、2 份订阅、1 个账号", dry)
	}
	if proxyOf(a1.ID) != a1.Proxy || proxyOf(a2.ID) != a2.Proxy {
		t.Fatal("dry_run 不该改 proxy_uuid")
	}

	got, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != (ProxyRotation{Nodes: 1, Subscriptions: 2, Users: 1, Rotated: 2}) {
		t.Fatalf("结果 %+v", got)
	}
	newA1, newA2 := proxyOf(a1.ID), proxyOf(a2.ID)
	if newA1 == a1.Proxy || newA2 == a2.Proxy || newA1 == newA2 {
		t.Fatalf("名单上的两份应各换成不同的新值：%s→%s，%s→%s", a1.Proxy, newA1, a2.Proxy, newA2)
	}
	if proxyOf(b.ID) != b.Proxy {
		t.Fatal("只在别的服务器上的订阅不该换")
	}
	if proxyOf(c.ID) != c.Proxy {
		t.Fatal("不在名单上的过期订阅不该换")
	}

	// 两台服务器的名单都下发新值，旧值不再出现
	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{sHit, sOther})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct{ server, node uuid.UUID }{{sHit, nHit}, {sOther, nOther}} {
		r, ok := rosterOf(rosters, n.server, n.node)
		if !ok {
			t.Fatalf("节点 %s 没有名单", n.node)
		}
		for _, u := range r.Users {
			if u.UUID == a1.Proxy || u.UUID == a2.Proxy {
				t.Fatalf("节点 %s 的名单里还有旧值 %s", n.node, u.UUID)
			}
		}
		if u, ok := hasUID(r, a1.UID); !ok || u.UUID != newA1 {
			t.Fatalf("节点 %s 上 a1 的名单项 %+v，期望新值 %s", n.node, u, newA1)
		}
	}

	var audits int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'server.proxy_identities.rotate' AND jsonb_exists(data->'server_ids', ?)`, sHit.String()).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("审计 %d 条，期望 1 条（dry_run 不写）", audits)
	}
}

// dropAfterFirst 第二次起的读取去掉一份订阅：模拟算完名单之后它的流量刚好用完、不再可服务。
type dropAfterFirst struct {
	inner ServingSubscriptions
	drop  uuid.UUID
	calls int
}

func (d *dropAfterFirst) ServingSubscriptions(ctx context.Context) ([]subsvc.ServingSubscription, error) {
	list, err := d.inner.ServingSubscriptions(ctx)
	d.calls++
	if err != nil || d.calls == 1 {
		return list, err
	}
	out := list[:0:0]
	for _, s := range list {
		if s.ID != d.drop {
			out = append(out, s)
		}
	}
	return out, nil
}

// 已在这一次名单上的订阅，算完名单后资格变了也要换掉：它的旧值已经泄露，以后重新进名单时不能再用。
func TestRotateServerProxyIdentitiesKeepsRosteredPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	pool := e.dPool(t, ctx, PoolActive)
	server := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	e.dNode(t, ctx, &pool, server, "active", 21011, "hit")
	v := e.dVersion(t, ctx, nil, nil, pool)
	a := e.dSub(t, ctx, e.dUser(t, ctx, "active", nil), v, subOpts{})
	b := e.dSub(t, ctx, e.dUser(t, ctx, "active", nil), v, subOpts{})
	e.svc.UseDelivery(&dropAfterFirst{inner: e.svc.subs, drop: a.ID}, e.svc.users, e.svc.versions)

	got, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{server}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subscriptions != 2 || got.Rotated != 2 {
		t.Fatalf("结果 %+v，期望名单上的 2 份都换", got)
	}
	for _, s := range []fixtureSub{a, b} {
		var p uuid.UUID
		if err := e.row(ctx, `SELECT proxy_uuid FROM subscriptions WHERE id = ?`, s.ID).Scan(&p); err != nil {
			t.Fatal(err)
		}
		if p == s.Proxy {
			t.Fatalf("订阅 %s 在名单上却没换", s.ID)
		}
	}
}
