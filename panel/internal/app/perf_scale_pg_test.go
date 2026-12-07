package app

import (
	"context"
	"fmt"
	"os"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/db"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

func measurePercentiles(name string, runs int, fn func() error) ([]time.Duration, error) {
	// 预热 1 次
	if err := fn(); err != nil {
		return nil, fmt.Errorf("%s warmup: %w", name, err)
	}
	durs := make([]time.Duration, runs)
	for i := 0; i < runs; i++ {
		t0 := time.Now()
		if err := fn(); err != nil {
			return nil, fmt.Errorf("%s run %d: %w", name, i, err)
		}
		durs[i] = time.Since(t0)
	}
	slices.Sort(durs)
	return durs, nil
}

func summarize(t *testing.T, name string, durs []time.Duration) {
	t.Helper()
	n := len(durs)
	med := durs[n/2]
	p95Idx := (n*95 + 99)/100 - 1
	if p95Idx >= n {
		p95Idx = n - 1
	}
	if p95Idx < 0 {
		p95Idx = 0
	}
	t.Logf("PERF %-28s n=%d min=%v median=%v p95=%v max=%v", name, n, durs[0], med, durs[p95Idx], durs[n-1])
}

// TestScalePerfHotspots measures end-to-end latency across 50k users / 500 nodes / 1.4M traffic rows.
// Only runs when PANDORA_PERF_DATABASE_URL is explicitly set.
func TestScalePerfHotspots(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PANDORA_PERF_DATABASE_URL"))
	if dsn == "" {
		t.Skip("PANDORA_PERF_DATABASE_URL not set")
	}
	ctx := context.Background()
	gdb, err := db.Open(ctx, db.Options{URL: dsn, MaxConns: 20, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("open perf db: %v", err)
	}
	t.Cleanup(func() { _ = gdb.Close() })

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	t.Setenv("PANDORA_ENV", "development")
	t.Setenv("PANDORA_DATABASE_URL", dsn)
	t.Setenv("PANDORA_REDIS_URL", "redis://"+mr.Addr()+"/0")
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))

	cfg := testConfig(t)
	cfg.Database.URL = cfg.Database.URL // keep secret loaded by testConfig? Reset URLs:
	r := &runtime{cfg: cfg, log: zap.NewNop(), db: gdb, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatalf("buildServices: %v", err)
	}
	t.Cleanup(svc.close)

	var adminID uuid.UUID
	if err := gdb.Conn(ctx).Raw(`SELECT id FROM users LIMIT 1`).Row().Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	actx := authn.With(ctx, authn.Principal{UserID: adminID, SessionID: "perf-adm", Audience: authn.AudienceAdmin})

	// 准备订阅测试（取一份订阅旋转令牌，开启 InfoNodes，绑定 200 个节点到同一池）
	var subID, userID, serverID uuid.UUID
	if err := gdb.Conn(ctx).Raw(`SELECT id, user_id FROM subscriptions ORDER BY node_uid LIMIT 1`).Row().Scan(&subID, &userID); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Conn(ctx).Raw(`SELECT id FROM servers WHERE name LIKE 'perf-srv-%' ORDER BY name LIMIT 1`).Row().Scan(&serverID); err != nil {
		t.Fatal(err)
	}
	// 让第 1 个池拥有 200 个节点以对齐 200 节点订阅压测
	if err := gdb.Conn(ctx).Exec(`
		INSERT INTO node_pool_members (pool_id, node_id)
		SELECT p.id, n.id
		  FROM node_pools p, nodes n
		 WHERE p.code = 'perf-pool-1' AND n.name LIKE 'perf-node-%'
		 ORDER BY n.node_no LIMIT 200
		ON CONFLICT DO NOTHING
	`).Error; err != nil {
		t.Fatal(err)
	}
	// 开启 InfoNodes 与订阅域名（取真实 prefix/token）
	infoOn := true
	_ = svc.settings.SetSubscriptionExtras(actx, settingssvc.SubscriptionExtrasUpdate{InfoNodes: &infoOn})
	uctx := authn.With(ctx, authn.Principal{UserID: userID, SessionID: "perf-u", Audience: authn.AudiencePublic})
	link, err := svc.sub.MyRotate(uctx, subID)
	if err != nil {
		t.Fatalf("rotate link: %v", err)
	}
	parts := strings.Split(strings.TrimSpace(link), "/")
	if len(parts) < 2 {
		t.Fatalf("unexpected link %q", link)
	}
	subPrefix, rawToken := parts[len(parts)-2], parts[len(parts)-1]

	// 启动登录基准账号（只建 1 个真 Argon2 账号）
	loginEmail := "perf-login-probe@example.test"
	loginPass := "PerfPass!2026x"
	if err := gdb.Conn(ctx).Exec(`DELETE FROM users WHERE email = ?`, loginEmail).Error; err == nil {
		rs, err := svc.identity.StartRegistration(ctx, loginEmail, "", "")
		if err == nil {
			_, _ = svc.identity.CompleteRegistration(ctx, rs.Token, rs.DevCode, loginPass)
		}
	}

	pullCtx := reqmeta.With(ctx, reqmeta.Meta{IP: "198.51.100.1", UserAgent: "mihomo/1.19.0"})

	// Optional CPU pprof output
	if profPath := os.Getenv("PANDORA_PERF_CPUPROF"); profPath != "" {
		f, err := os.Create(profPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		defer func() {
			pprof.StopCPUProfile()
			_ = f.Close()
		}()
	}

	runs := 10
	// 1. 订阅拉取（InfoNodes=true，200 节点）
	durs, err := measurePercentiles("sub_pull_200_infonodes", runs, func() error {
		res, err := svc.sub.Pull(pullCtx, subsvc.PullRequest{Prefix: subPrefix, Token: rawToken})
		if err != nil {
			return err
		}
		if len(res.Body) < 1000 {
			return fmt.Errorf("unexpected body len %d", len(res.Body))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "1.SubPull(200,InfoNodes)", durs)

	// 1b. 订阅条件拉取（If-None-Match 304）
	firstPull, err := svc.sub.Pull(pullCtx, subsvc.PullRequest{Prefix: subPrefix, Token: rawToken})
	if err != nil {
		t.Fatal(err)
	}
	durs, err = measurePercentiles("sub_pull_304", runs, func() error {
		res, err := svc.sub.Pull(pullCtx, subsvc.PullRequest{Prefix: subPrefix, Token: rawToken, IfNoneMatch: firstPull.ETag})
		if err != nil {
			return err
		}
		if !res.NotModified {
			return fmt.Errorf("expected NotModified=true")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "1b.SubPull(IfNoneMatch304)", durs)

	// 2. 节点拉取全量用户（single server across 50k active subs）
	durs, err = measurePercentiles("node_rosters_1srv_50k", 5, func() error {
		m, err := svc.node.Rosters(ctx, []uuid.UUID{serverID})
		if err != nil {
			return err
		}
		if len(m[serverID]) == 0 {
			return fmt.Errorf("empty roster for server %s", serverID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "2.NodeRosters(1srv,50k)", durs)

	// 3a. 后台用户列表（50k 用户 + offset 10000）
	sortCreated := identitysvc.UserSort{Key: identitysvc.SortCreated, Desc: true}
	durs, err = measurePercentiles("admin_users_page", runs, func() error {
		_, total, err := svc.identity.ListUsers(actx, identitysvc.UserFilter{}, sortCreated, 50, 10000)
		if err != nil {
			return err
		}
		if total < 50000 {
			return fmt.Errorf("unexpected user total %d", total)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "3a.AdminUsers(off10k)", durs)

	// 3b. 后台用户模糊搜索（50k 用户 ILIKE）
	durs, err = measurePercentiles("admin_users_search", runs, func() error {
		_, _, err := svc.identity.ListUsers(actx, identitysvc.UserFilter{Query: "perfuser-42"}, sortCreated, 50, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "3b.AdminUsersSearch(ILIKE)", durs)

	// 3c. 后台订单列表（50k 订单 offset 10000）
	durs, err = measurePercentiles("admin_orders_page", runs, func() error {
		res, err := svc.order.AdminOrders(actx, ordersvc.ListFilter{Limit: 50, Offset: 10000})
		if err != nil {
			return err
		}
		if res.Total < 50000 {
			return fmt.Errorf("unexpected order total %d", res.Total)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "3c.AdminOrders(off10k)", durs)

	// 3d. 后台工单队列（10k 工单 + 30k 消息 Recent）
	durs, err = measurePercentiles("admin_tickets_recent", runs, func() error {
		_, total, err := svc.support.Queue(actx, supportsvc.QueueFilter{Recent: true, Limit: 50, Offset: 0})
		if err != nil {
			return err
		}
		if total < 10000 {
			return fmt.Errorf("unexpected ticket total %d", total)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "3d.SupportQueue(Recent)", durs)

	// 4. 登录（50k 用户 + Argon2id + miniredis）
	durs, err = measurePercentiles("auth_login", 5, func() error {
		_, err := svc.auth.Login(ctx, authn.AudiencePublic, loginEmail, loginPass)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "4.AuthLogin(50k+Argon2)", durs)

	// 5. 前台首屏快照 & 套餐目录
	durs, err = measurePercentiles("customer_home", runs, func() error {
		_, _ = svc.home.Home(ctx)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "5.CustomerHome(cached)", durs)

	// 6. 流量报表（30d 聚合 1.1M 小时行）
	now := time.Now().UTC()
	durs, err = measurePercentiles("usage_traffic_by_node", 5, func() error {
		_, err := svc.usage.TrafficByNode(actx, now.Add(-30*24*time.Hour), now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	summarize(t, "6.TrafficByNode(30d/1.1M)", durs)
}
