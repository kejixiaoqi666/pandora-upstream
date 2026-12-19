package service

// 按服务器换代理身份的旧凭据宽限（迁移 00239）在订阅侧的契约：拉取只给新值；名单带旧值到期为止；
// 宽限期里两个用户号的流量记到同一份；宽限结束后旧用户号仍归这一份；立即作废旧凭据的路径都结束宽限。

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// openGraces 是这份订阅没结束的宽限条数。
func openGraces(t *testing.T, e *env, ctx context.Context, subID uuid.UUID) int {
	t.Helper()
	return countRows(t, e, ctx, `SELECT count(*) FROM subscription_proxy_graces WHERE subscription_id = ? AND ended_at IS NULL`, subID)
}

// servingGrace 是名单里这份订阅带的宽限（没有为 nil）。
func servingGrace(t *testing.T, e *env, ctx context.Context, subID uuid.UUID) *ProxyGrace {
	t.Helper()
	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := servingByID(list)[subID]
	if !ok {
		t.Fatalf("%s 不在名单里", subID)
	}
	return s.Grace
}

func TestProxyGraceLifecyclePG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	e := de.env
	oldProxy := proxyUUIDOf(t, e, ctx, sub.ID)
	srv := uuid.New()
	start := time.Now()
	e.svc.now = func() time.Time { return start }

	if n, err := e.svc.RotateProxyUUIDs(ctx, []uuid.UUID{sub.ID}, 24*time.Hour, []uuid.UUID{srv}); err != nil || n != 1 {
		t.Fatalf("换身份：n=%d err=%v", n, err)
	}
	newProxy := proxyUUIDOf(t, e, ctx, sub.ID)
	g := servingGrace(t, e, ctx, sub.ID)
	if newProxy == oldProxy || g == nil || g.ProxyUUID != oldProxy || g.NodeUID <= 0 || g.NodeUID == sub.NodeUID ||
		!slices.Equal(g.Excluded, []uuid.UUID{srv}) {
		t.Fatalf("宽限 %+v，旧值 %s，新值 %s，主用户号 %d", g, oldProxy, newProxy, sub.NodeUID)
	}
	graceUID := g.NodeUID

	// 拉订阅只给新值
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if body := string(res.Body); !strings.Contains(body, newProxy.String()) || strings.Contains(body, oldProxy.String()) {
		t.Fatal("拉取应只含新 proxy_uuid")
	}

	// 同一批里两个用户号的流量记到同一份，一条 upsert 不能两次碰同一行
	got := chargeOK(t, e, ctx, TrafficCharge{UID: graceUID, Bytes: 400}, TrafficCharge{UID: sub.NodeUID, Bytes: 600})
	if got[graceUID] != sub.ID || got[sub.NodeUID] != sub.ID || chargeUsageTotal(t, e, ctx, sub.ID) != 1000 {
		t.Fatalf("映射 %v，用量 %d，应为同一份 1000", got, chargeUsageTotal(t, e, ctx, sub.ID))
	}

	// 没到期的不收；到期后到期扫描结束它，名单不再带
	e.svc.now = func() time.Time { return start.Add(23 * time.Hour) }
	if st, err := e.svc.ExpireDue(ctx); err != nil || st.EndedProxyGraces != 0 {
		t.Fatalf("没到期：%+v %v", st, err)
	}
	e.svc.now = func() time.Time { return start.Add(25 * time.Hour) }
	if servingGrace(t, e, ctx, sub.ID) != nil {
		t.Fatal("过了到期时间、扫描还没收时，名单也不该再带旧值")
	}
	if st, err := e.svc.ExpireDue(ctx); err != nil || st.EndedProxyGraces != 1 || openGraces(t, e, ctx, sub.ID) != 0 {
		t.Fatalf("到期：%+v %v", st, err)
	}

	// 结束后迟到的流量、访问留证与观察组的反查仍认旧用户号
	if got := chargeOK(t, e, ctx, TrafficCharge{UID: graceUID, Bytes: 350}); got[graceUID] != sub.ID {
		t.Fatalf("迟到流量找不到订阅：%v", got)
	}
	if n := chargeUsageTotal(t, e, ctx, sub.ID); n != 1350 {
		t.Fatalf("用量 %d，应为 1350", n)
	}
	uids, err := e.svc.NodeUIDsByUser(ctx, user)
	if err != nil || !slices.Equal(uids, []int64{min(sub.NodeUID, graceUID), max(sub.NodeUID, graceUID)}) {
		t.Fatalf("NodeUIDsByUser = %v %v", uids, err)
	}
	owners, err := e.svc.SubscriptionsByNodeUIDs(ctx, []int64{sub.NodeUID, graceUID})
	if err != nil || len(owners) != 1 || owners[0].ID != sub.ID {
		t.Fatalf("SubscriptionsByNodeUIDs = %+v %v", owners, err)
	}
	watch, err := e.svc.SubscriptionsByUID(ctx, []int64{graceUID})
	if err != nil || len(watch) != 1 || watch[0].SubscriptionID != sub.ID || watch[0].UID != graceUID {
		t.Fatalf("SubscriptionsByUID = %+v %v", watch, err)
	}

	// 再换一次带宽限：只留一条没结束的，记的是上一次的新值；不带宽限再换则全部结束
	if _, err := e.svc.RotateProxyUUIDs(ctx, []uuid.UUID{sub.ID}, 6*time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if g := servingGrace(t, e, ctx, sub.ID); openGraces(t, e, ctx, sub.ID) != 1 || g == nil || g.ProxyUUID != newProxy || len(g.Excluded) != 0 {
		t.Fatalf("第二次宽限 %+v", g)
	}
	if _, err := e.svc.RotateProxyUUIDs(ctx, []uuid.UUID{sub.ID}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if openGraces(t, e, ctx, sub.ID) != 0 || servingGrace(t, e, ctx, sub.ID) != nil {
		t.Fatal("不带宽限再换应结束宽限")
	}

	// 彻底删除连旧用户号名下的分流审计与宽限行一起清
	var srvID uuid.UUID
	var auditID int64
	if err := e.row(ctx, `INSERT INTO servers (name) VALUES ('grace-purge') RETURNING id`).Scan(&srvID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO audit_names (name) VALUES ('grace-purge') RETURNING id`).Scan(&auditID); err != nil {
		t.Fatal(err)
	}
	e.exec(t, ctx, `INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (?, current_date, ?, ?, 5)`, graceUID, auditID, srvID)
	e.exec(t, ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, user)
	e.exec(t, ctx, `SELECT purge_user_data(?)`, user)
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_proxy_graces WHERE subscription_id = ?`, sub.ID); n != 0 {
		t.Fatalf("宽限行残留 %d", n)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM audit_daily WHERE node_uid = ?`, graceUID); n != 0 {
		t.Fatalf("旧用户号的审计残留 %d", n)
	}
}

// 单份换链接（用户、后台）、入内鬼组、后台终止都立即作废旧凭据，宽限一并结束。
func TestProxyGraceEndsOnImmediateRevokePG(t *testing.T) {
	cases := map[string]func(de *deliveryEnv, ctx context.Context, user uuid.UUID, sub Subscription) error{
		"MyRotate": func(de *deliveryEnv, ctx context.Context, user uuid.UUID, sub Subscription) error {
			_, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID)
			return err
		},
		"AdminRotate": func(de *deliveryEnv, ctx context.Context, _ uuid.UUID, sub Subscription) error {
			_, err := de.svc.AdminRotate(adminCtx(ctx, newUser(t, de.env, ctx)), sub.ID, "泄露")
			return err
		},
		"RotateNodeIdentities": func(de *deliveryEnv, ctx context.Context, user uuid.UUID, _ Subscription) error {
			_, err := de.svc.RotateNodeIdentities(ctx, user)
			return err
		},
		"AdminTerminate": func(de *deliveryEnv, ctx context.Context, _ uuid.UUID, sub Subscription) error {
			_, err := de.svc.AdminTerminate(adminCtx(ctx, newUser(t, de.env, ctx)), sub.ID, "违规")
			return err
		},
	}
	for name, revoke := range cases {
		t.Run(name, func(t *testing.T) {
			de, ctx, user, sub := rotateSetup(t)
			if _, err := de.svc.RotateProxyUUIDs(ctx, []uuid.UUID{sub.ID}, 24*time.Hour, nil); err != nil {
				t.Fatal(err)
			}
			if err := revoke(de, ctx, user, sub); err != nil {
				t.Fatal(err)
			}
			if n := openGraces(t, de.env, ctx, sub.ID); n != 0 {
				t.Fatalf("还有 %d 条没结束的宽限", n)
			}
			if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_proxy_graces WHERE subscription_id = ?`, sub.ID); n != 1 {
				t.Fatalf("宽限行应留着做归属，得到 %d", n)
			}
		})
	}
}

// 宽限只跟着它换成的那个新值：之后订阅又换了身份却没结束宽限（只回滚程序期间旧程序换的，它不知道这张表），
// 名单不再带旧值，再升回新版也不会复活。
func TestProxyGraceIgnoredAfterForeignRotatePG(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	if _, err := de.svc.RotateProxyUUIDs(ctx, []uuid.UUID{sub.ID}, 24*time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if servingGrace(t, de.env, ctx, sub.ID) == nil {
		t.Fatal("刚换完应带宽限")
	}
	de.exec(t, ctx, `UPDATE subscriptions SET proxy_uuid = gen_random_uuid() WHERE id = ?`, sub.ID)
	if g := servingGrace(t, de.env, ctx, sub.ID); g != nil {
		t.Fatalf("订阅又换过身份，名单不该再带旧值：%+v", g)
	}
}
