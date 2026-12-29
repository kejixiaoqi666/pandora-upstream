//go:build dev

package app

// 开发构建专用（-tags dev，正式构建与发布包里没有这个文件）：pandora dev seed 给本机与 orb 的开发库灌一套固定的虚构数据。
// 全部经各模块的 service 写（与后台、节点端走同一条路径），不直接写表；钱经人工开单、线下收款与后台调账进账本，
// 灌完数据巡检不报违例。整套在一个事务里：中途失败什么都不留，下次重跑从头来；管理员账号已在就当已经灌过，什么都不做。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/spf13/cobra"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 种子账号（邮箱都在保留域 example.test，与前端假后端的演示账号同名）。三个账号同一个口令，只给开发库用。
const (
	devSeedAdmin    = "admin@example.test"
	devSeedUser     = "user@example.test"
	devSeedReseller = "reseller@example.test"
	devSeedPassword = "pandora-dev-pass1"
)

// devSeedAccounts 是种子账号与身份，/__dev 首页与 preflight 也读它。
var devSeedAccounts = []struct{ Email, Role string }{
	{devSeedAdmin, "管理员（后台）"},
	{devSeedUser, "普通用户（用户端）：生效、已过期、一次性、待付各一份"},
	{devSeedReseller, "分销商（用户端分销中心，已审核通过）"},
}

// addDevCommands 挂 pandora dev 子命令（只在开发构建里有）。
func addDevCommands(root *cobra.Command, configPath *string) {
	dev := &cobra.Command{Use: "dev", Short: "开发构建专用：灌种子数据（只认 PANDORA_ENV=development）"}
	dev.AddCommand(&cobra.Command{
		Use:   "seed",
		Short: "灌种子数据：管理员、普通用户、分销商，可服务的线路，几种套餐与不同状态的订阅（可重复执行）",
		RunE: func(c *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(c.Context(), 3*time.Minute)
			defer cancel()
			r, err := openRuntime(ctx, *configPath)
			if err != nil {
				return err
			}
			defer r.close()
			if r.cfg.Env != config.EnvDevelopment {
				return fmt.Errorf("dev seed 只在 PANDORA_ENV=development 下执行（现在是 %q）", r.cfg.Env)
			}
			svc, err := buildServices(r)
			if err != nil {
				return err
			}
			defer svc.close()
			return cliError(devSeed(ctx, r, svc, c.OutOrStdout()))
		},
	})
	dev.AddCommand(&cobra.Command{
		Use:   "integrity",
		Short: "跑一轮数据巡检（与 worker 的 report:integrity 同一套检查），有违例时退出码 1",
		RunE: func(c *cobra.Command, _ []string) error {
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				if err := svc.report.RunIntegrity(ctx); err != nil {
					return err
				}
				t, err := svc.report.Tasks(ctx)
				if err != nil {
					return err
				}
				bad := 0
				for _, it := range t.Integrity {
					fmt.Fprintf(c.OutOrStdout(), "  %-32s %d\n", it.Code, it.Count)
					if it.Count > 0 {
						bad++
					}
				}
				if bad > 0 {
					return fmt.Errorf("数据巡检有 %d 项违例（处理见 data-repair skill）", bad)
				}
				fmt.Fprintf(c.OutOrStdout(), "数据巡检 %d 项都是 0\n", len(t.Integrity))
				return nil
			})
		},
	})
	root.AddCommand(dev)
}

// devSeedPlans 是灌进去的几种套餐（名字唯一，后台按名字认）。
type devSeedPlans struct {
	standard, advanced, oneTime catalogsvc.PlanDetail
}

func devSeed(ctx context.Context, r *runtime, svc *services, out io.Writer) error {
	switch _, err := svc.identity.FindByEmail(ctx, devSeedAdmin); {
	case err == nil:
		fmt.Fprintf(out, "种子数据已在（%s 已存在），不重复灌\n", devSeedAdmin)
		return nil
	case errs.As(err).Code != errs.NotFound:
		return err
	}
	// 节点接入要 CA：与 serve 启动同一个装载（没有就生成并封存）
	ca, err := svc.fleet.LoadOrCreateCA(ctx, svc.sealer)
	if err != nil {
		return fmt.Errorf("节点 CA: %w", err)
	}
	svc.node.UseEnrollment(ca, nodesvc.InstallTarget{BaseURL: r.cfg.PublicBaseURL, Host: "127.0.0.1", Port: 9443})

	return svc.tx.Do(ctx, func(ctx context.Context) error {
		admin, err := svc.identity.CreateUser(ctx, devSeedAdmin, devSeedPassword)
		if err != nil {
			return fmt.Errorf("建管理员: %w", err)
		}
		if err := svc.auth.GrantAdmin(ctx, admin.ID); err != nil {
			return err
		}
		user, err := svc.identity.CreateUser(ctx, devSeedUser, devSeedPassword)
		if err != nil {
			return fmt.Errorf("建普通用户: %w", err)
		}
		reseller, err := svc.identity.CreateUser(ctx, devSeedReseller, devSeedPassword)
		if err != nil {
			return fmt.Errorf("建分销商账号: %w", err)
		}
		// 种子账号登录后直接进外框；协议页拿新注册的账号看
		for _, id := range []uuid.UUID{user.ID, reseller.ID} {
			if err := svc.identity.AcceptTerms(authn.With(ctx, authn.Principal{UserID: id, SessionID: uuid.NewString(),
				Audience: authn.AudiencePublic, AMR: []string{"dev_seed"}})); err != nil {
				return fmt.Errorf("同意协议: %w", err)
			}
		}
		// 后台操作以种子管理员的身份做（审计里的操作人就是他）
		adminCtx := authn.With(ctx, authn.Principal{UserID: admin.ID, SessionID: uuid.NewString(),
			Audience: authn.AudienceAdmin, AMR: []string{"dev_seed"}})

		poolID, err := devSeedLine(adminCtx, svc)
		if err != nil {
			return fmt.Errorf("建线路: %w", err)
		}
		plans, err := devSeedCatalog(adminCtx, svc, poolID)
		if err != nil {
			return fmt.Errorf("建套餐: %w", err)
		}
		if err := devSeedSubscriptions(adminCtx, svc, user.ID, plans); err != nil {
			return fmt.Errorf("开订阅: %w", err)
		}
		if err := devSeedResellerAccount(ctx, adminCtx, svc, reseller.ID); err != nil {
			return fmt.Errorf("开分销商: %w", err)
		}
		fmt.Fprintf(out, "种子数据已灌好（口令都是 %s）：\n", devSeedPassword)
		for _, a := range devSeedAccounts {
			fmt.Fprintf(out, "  %-24s %s\n", a.Email, a.Role)
		}
		return nil
	})
}

// devSeedLine 建一条可服务的线路：权限组、服务器、经接入令牌与 CSR 的真接入、在役节点、一拍心跳（同节点端接入后的状态）。
func devSeedLine(ctx context.Context, svc *services) (uuid.UUID, error) {
	poolID, err := svc.node.CreatePool(ctx, nodesvc.PoolCreate{Code: "dev", Name: "开发线路", Region: "日本"})
	if err != nil {
		return uuid.Nil, err
	}
	srv, err := svc.node.CreateServer(ctx, nodesvc.ServerInput{
		Name: "开发服务器 1", Region: "JP 东京", Hostname: "dev-node-1.example.test", PublicIPv4: "203.0.113.10",
	})
	if err != nil {
		return uuid.Nil, err
	}
	tok, err := svc.node.IssueBootstrapToken(ctx, srv.ID, 0, false)
	if err != nil {
		return uuid.Nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return uuid.Nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "node"}}, key)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := svc.node.Enroll(ctx, nodesvc.EnrollInput{
		Token: tok.Token, CSRDER: csr, RequestID: "dev-seed",
		Host:         nodesvc.EnrollHostInfo{Hostname: "dev-node-1", OS: "linux", Arch: "amd64", CPUCores: 2},
		AgentVersion: "dev", RemoteIP: "203.0.113.10",
	}); err != nil {
		return uuid.Nil, fmt.Errorf("节点接入: %w", err)
	}
	rate := decimal.NewFromInt(1)
	n, err := svc.node.CreateNodeServing(ctx, true, nodesvc.NodeInput{
		Name: "开发 · 东京 01", ServerID: &srv.ID, PoolIDs: []uuid.UUID{poolID}, NodeType: "shadowsocks",
		ServerHost: "dev-node-1.example.test", ServerPort: 22101, TrafficRate: &rate,
		DisplayName: "东京 01", CountryCode: "JP", ProtocolConfig: json.RawMessage(`{"cipher":"aes-128-gcm"}`),
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("建节点: %w", err)
	}
	// 套餐上架要求线路里有「有过心跳」的在役节点；这一拍之后没有真节点端，后台会显示离线，不影响上架
	if err := svc.node.RecordHeartbeat(ctx, srv.ID, []nodesvc.NodeRuntime{{NodeID: n.ID, Status: nodesvc.RuntimeRunning}}, nil, time.Now()); err != nil {
		return uuid.Nil, fmt.Errorf("心跳: %w", err)
	}
	return poolID, nil
}

// devSeedCatalog 建两种订阅套餐、一种一次性套餐（都上架）和一个没上架的草稿套餐。
func devSeedCatalog(ctx context.Context, svc *services, poolID uuid.UUID) (devSeedPlans, error) {
	gib := func(n int64) *int64 { v := n << 30; return &v }
	intp := func(n int) *int { return &n }
	yuan := func(s string) decimal.Decimal { return decimal.RequireFromString(s) }
	sales := catalogsvc.SalesInput{Visibility: catalogsvc.VisibilityPublic, AllowNewPurchase: true, AllowRenewal: true, AllowUpgrade: true}
	pools := []uuid.UUID{poolID}
	var p devSeedPlans
	var err error
	p.standard, err = svc.catalog.CreatePlan(ctx, catalogsvc.PlanCreate{
		Kind: catalogsvc.KindSubscription, Name: "开发 · 标准", Publish: true, PoolIDs: pools, Sales: sales,
		Usage: catalogsvc.UsageInput{TrafficBytes: gib(100), MaxDevices: intp(3)},
		Tiers: []catalogsvc.TierInput{
			{BillingInterval: catalogsvc.IntervalMonth, IntervalCount: 1, UnitAmount: yuan("15.00")},
			{BillingInterval: catalogsvc.IntervalMonth, IntervalCount: 3, UnitAmount: yuan("40.00")},
			{BillingInterval: catalogsvc.IntervalYear, IntervalCount: 1, UnitAmount: yuan("150.00")},
		},
	})
	if err != nil {
		return p, err
	}
	recommended := sales
	recommended.Recommended = true
	p.advanced, err = svc.catalog.CreatePlan(ctx, catalogsvc.PlanCreate{
		Kind: catalogsvc.KindSubscription, Name: "开发 · 进阶", Publish: true, PoolIDs: pools, Sales: recommended,
		Usage: catalogsvc.UsageInput{TrafficBytes: gib(300), MaxDevices: intp(5)},
		Tiers: []catalogsvc.TierInput{
			{BillingInterval: catalogsvc.IntervalMonth, IntervalCount: 1, UnitAmount: yuan("30.00")},
			{BillingInterval: catalogsvc.IntervalYear, IntervalCount: 1, UnitAmount: yuan("300.00")},
		},
	})
	if err != nil {
		return p, err
	}
	oneTimeSales := sales
	oneTimeSales.AllowRenewal = false
	p.oneTime, err = svc.catalog.CreatePlan(ctx, catalogsvc.PlanCreate{
		Kind: catalogsvc.KindOneTime, Name: "开发 · 流量包 200G", Publish: true, PoolIDs: pools, Sales: oneTimeSales,
		Usage:   catalogsvc.UsageInput{TrafficBytes: gib(200), MaxDevices: intp(3)},
		OneTime: &catalogsvc.OneTimeInput{UnitAmount: yuan("50.00"), ValidityDays: intp(365)},
	})
	if err != nil {
		return p, err
	}
	// 草稿：不发布，后台套餐列表里看得到「未上架」
	_, err = svc.catalog.CreatePlan(ctx, catalogsvc.PlanCreate{
		Kind: catalogsvc.KindSubscription, Name: "开发 · 草稿（未上架）", PoolIDs: pools, Sales: sales,
		Usage: catalogsvc.UsageInput{TrafficBytes: gib(50), MaxDevices: intp(1)},
		Tiers: []catalogsvc.TierInput{{BillingInterval: catalogsvc.IntervalMonth, IntervalCount: 1, UnitAmount: yuan("9.90")}},
	})
	return p, err
}

// devPrice 取套餐在售的某一档价。
func devPrice(p catalogsvc.PlanDetail, interval string, count int) (uuid.UUID, error) {
	for _, pr := range p.Prices {
		if pr.BillingInterval == interval && pr.IntervalCount == count && pr.Status == catalogsvc.PriceActive {
			return pr.ID, nil
		}
	}
	return uuid.Nil, fmt.Errorf("套餐 %s 没有 %s×%d 的在售价", p.Name, interval, count)
}

// devSeedSubscriptions 给普通用户开四份，经后台人工开单（与运营在后台开单同一条路径）：
// 标准月付线下已收款（生效）、流量包赠送（生效）、进阶月付线下已收款后终止（已过期）、进阶年付待用户支付（待付订单）；
// 另经后台调账给他 20 元余额。线下收款与调账都记账本。
func devSeedSubscriptions(ctx context.Context, svc *services, userID uuid.UUID, p devSeedPlans) error {
	manual := func(plan catalogsvc.PlanDetail, interval string, count int, settlement, ref, reason string) (ordersvc.Created, error) {
		priceID, err := devPrice(plan, interval, count)
		if err != nil {
			return ordersvc.Created{}, err
		}
		return svc.order.CreateManualOrder(ctx, ordersvc.ManualOrderInput{
			UserID: userID, PlanID: plan.ID, PriceID: priceID, Reason: reason, Settlement: settlement, Reference: ref,
			Target: &ordersvc.Choice{Kind: ordersvc.PlacementNew},
		})
	}
	if _, err := manual(p.standard, catalogsvc.IntervalMonth, 1, ordersvc.SettlementOffline, "DEV-SEED-0001", "开发种子：线下已收款的月付"); err != nil {
		return err
	}
	if _, err := manual(p.oneTime, catalogsvc.IntervalOneTime, 1, ordersvc.SettlementGrant, "", "开发种子：赠送的流量包"); err != nil {
		return err
	}
	before, err := devUserSubs(ctx, svc, userID)
	if err != nil {
		return err
	}
	if _, err := manual(p.advanced, catalogsvc.IntervalMonth, 1, ordersvc.SettlementOffline, "DEV-SEED-0002", "开发种子：之后终止的月付"); err != nil {
		return err
	}
	after, err := devUserSubs(ctx, svc, userID)
	if err != nil {
		return err
	}
	var ended uuid.UUID
	for id := range after {
		if !before[id] {
			ended = id
		}
	}
	if ended == uuid.Nil {
		return errors.New("找不到刚开的进阶订阅")
	}
	if _, err := svc.sub.AdminTerminate(ctx, ended, "开发种子：演示已过期"); err != nil {
		return err
	}
	if _, err := manual(p.advanced, catalogsvc.IntervalYear, 1, ordersvc.SettlementPending, "", "开发种子：待用户支付的年付"); err != nil {
		return err
	}
	_, err = svc.ledger.AdjustBalance(ctx, ledgersvc.Adjustment{UserID: userID, Amount: decimal.RequireFromString("20.00"), Reason: "开发种子：演示余额"})
	return err
}

// devUserSubs 是用户名下全部订阅的 id（后台用户列表同一个读口）。
func devUserSubs(ctx context.Context, svc *services, userID uuid.UUID) (map[uuid.UUID]bool, error) {
	m, err := svc.sub.AdminSubs(ctx, []uuid.UUID{userID})
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	for _, s := range m[userID].Subscriptions {
		out[s.ID] = true
	}
	return out, nil
}

// devSeedResellerAccount 打开分销（统一 8 折、每天 10 份），以分销商本人提交申请、管理员审核通过，再给他 100 元余额进货。
func devSeedResellerAccount(ctx, adminCtx context.Context, svc *services, userID uuid.UUID) error {
	if err := svc.settings.SetResellerSettings(adminCtx, settingssvc.ResellerSettings{Enabled: true, DiscountBP: 2000, DailyLimit: 10}); err != nil {
		return err
	}
	userCtx := authn.With(ctx, authn.Principal{UserID: userID, SessionID: uuid.NewString(),
		Audience: authn.AudiencePublic, AMR: []string{"dev_seed"}})
	app, err := svc.reseller.Apply(userCtx, resellersvc.ApplyInput{Contact: "tg: @dev_reseller", Channel: "开发演示", ExpectedVolume: "10 份 / 天"})
	if err != nil {
		return err
	}
	if err := svc.reseller.Approve(adminCtx, app.ID, resellersvc.ApproveInput{}); err != nil {
		return err
	}
	_, err = svc.ledger.AdjustBalance(adminCtx, ledgersvc.Adjustment{UserID: userID, Amount: decimal.RequireFromString("100.00"), Reason: "开发种子：分销商进货余额"})
	return err
}
