package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 按服务器换代理身份带宽限：所选服务器的名单（池节点与独立授权节点）随即只有新值；没选的服务器新旧两份都发，
// 旧值用自己的用户号、限额同主凭据；宽限期里再预览，名单上的两个号只算一份；不带宽限再换，旧值从所有名单消失。
func TestRotateServerProxyIdentitiesGracePG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	pool := e.dPool(t, ctx, PoolActive)
	sHit := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	sOK := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	nHit := e.dNode(t, ctx, &pool, sHit, "active", 21101, "hit")
	nHitGrant := e.dNode(t, ctx, nil, sHit, "active", 21103, "hit-grant")
	nOK := e.dNode(t, ctx, &pool, sOK, "active", 21102, "ok")
	nOKGrant := e.dNode(t, ctx, nil, sOK, "active", 21104, "ok-grant")
	throttle, devices := 50000, 3
	ver := e.dVersion(t, ctx, &throttle, &devices, pool)
	u := e.dUser(t, ctx, "active", nil)
	sub := e.dSub(t, ctx, u, ver, subOpts{})
	for _, n := range []uuid.UUID{nHitGrant, nOKGrant} {
		e.mustExec(t, ctx, `INSERT INTO node_grants (node_id, user_id, subscription_id, source, status) VALUES (?, ?, ?, 'admin', 'active')`, n, u, sub.ID)
	}

	for _, bad := range []int{-1, 73} {
		_, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit}, false, bad)
		_ = invWantCode(t, err, errs.ValidationFailed)
	}
	got, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit}, false, 24)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rotated != 1 || got.GraceHours != 24 {
		t.Fatalf("结果 %+v", got)
	}
	var newProxy uuid.UUID
	var graceUID int64
	if err := e.row(ctx, `SELECT s.proxy_uuid, g.grace_node_uid FROM subscriptions s
		JOIN subscription_proxy_graces g ON g.subscription_id = s.id AND g.ended_at IS NULL WHERE s.id = ?`, sub.ID).Scan(&newProxy, &graceUID); err != nil {
		t.Fatal(err)
	}

	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{sHit, sOK})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uuid.UUID{nHit, nHitGrant} {
		r, _ := rosterOf(rosters, sHit, n)
		if m, ok := hasUID(r, sub.UID); !ok || m.UUID != newProxy || len(r.Users) != 1 {
			t.Fatalf("涉事服务器节点 %s 的名单应只有新值，得到 %+v", n, r.Users)
		}
	}
	for _, n := range []uuid.UUID{nOK, nOKGrant} {
		r, _ := rosterOf(rosters, sOK, n)
		m, okM := hasUID(r, sub.UID)
		g, okG := hasUID(r, graceUID)
		if !okM || !okG || m.UUID != newProxy || g.UUID != sub.Proxy ||
			g.SpeedLimitKbps != m.SpeedLimitKbps || g.DeviceLimit != m.DeviceLimit {
			t.Fatalf("没选的服务器节点 %s 应新旧都发、限额相同，得到 %+v", n, r.Users)
		}
	}

	dry, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sOK}, true, 24)
	if err != nil || dry.OnRoster != 1 || dry.Subscriptions != 1 {
		t.Fatalf("宽限期里预览 %+v %v", dry, err)
	}

	if _, err := e.svc.RotateServerProxyIdentities(ctx, []uuid.UUID{sHit}, false, 0); err != nil {
		t.Fatal(err)
	}
	rosters, err = e.svc.Rosters(ctx, []uuid.UUID{sHit, sOK})
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range rosters {
		for _, r := range list {
			if len(r.Users) != 1 || r.Users[0].UID != sub.UID {
				t.Fatalf("不带宽限再换后名单应只剩主用户号，节点 %s 得到 %+v", r.NodeID, r.Users)
			}
		}
	}
}
