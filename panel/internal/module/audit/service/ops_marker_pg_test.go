package service

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/audit/repo"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// opsCtx 是 userCtx 加上运维标记（带对了运维令牌的请求）。
func opsCtx(ctx context.Context, user uuid.UUID, ip string) context.Context {
	ctx = userCtx(ctx, user, ip)
	m := reqmeta.From(ctx)
	m.Ops = true
	return reqmeta.With(ctx, m)
}

// 运维请求的审计（00130）：照记并标 ops，访问明细里能看到；同源聚类、同源判断（佣金）、画像的同源账号不算它。
func TestOpsAuditMarkedAndExcludedPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	svc := mustService(t, repo.New(d))

	opsIP, userIP := "203.0.113.40", "203.0.113.41"
	u1, u2 := uuid.New(), uuid.New()
	for _, u := range []uuid.UUID{u1, u2} {
		if err := svc.Write(opsCtx(ctx, u, opsIP), Event{Action: "user.login"}); err != nil {
			t.Fatal(err)
		}
	}

	list, err := svc.IPClusters(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if findClusterByIP(list, opsIP) != nil {
		t.Fatal("两个账号只经运维请求共用来源，不该成同源聚类")
	}
	if shared, err := svc.SharesSource(ctx, u1, u2); err != nil || shared {
		t.Fatalf("只经运维请求共用来源不算同源：%v %v", shared, err)
	}
	act, err := svc.UserActivity(ctx, u1)
	if err != nil {
		t.Fatal(err)
	}
	if len(act.IPs) != 0 {
		t.Fatalf("画像来源不算运维请求：%+v", act.IPs)
	}

	evs, err := svc.AccessEvents(ctx, AccessQuery{IP: opsIP, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || !evs[0].Ops || !evs[1].Ops {
		t.Fatalf("访问明细应列出 2 条并带运维标记：%+v", evs)
	}

	// 对照：同样两个账号经普通请求共用另一个来源，就是同源
	for _, u := range []uuid.UUID{u1, u2} {
		if err := svc.Write(userCtx(ctx, u, userIP), Event{Action: "user.login"}); err != nil {
			t.Fatal(err)
		}
	}
	list, err = svc.IPClusters(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if c := findClusterByIP(list, userIP); c == nil || c.Accounts != 2 {
		t.Fatalf("普通请求共用来源应成聚类：%+v", c)
	}
	if shared, err := svc.SharesSource(ctx, u1, u2); err != nil || !shared {
		t.Fatalf("普通请求共用来源应算同源：%v %v", shared, err)
	}
	evs, err = svc.AccessEvents(ctx, AccessQuery{IP: userIP, Limit: 10})
	if err != nil || len(evs) != 2 || evs[0].Ops {
		t.Fatalf("普通请求不带运维标记：%+v %v", evs, err)
	}
}
