package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	accessrepo "github.com/aegispanel/aegis/internal/module/access/repo"
	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	appearancerepo "github.com/aegispanel/aegis/internal/module/appearance/repo"
	appearancesvc "github.com/aegispanel/aegis/internal/module/appearance/service"
	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	authrepo "github.com/aegispanel/aegis/internal/module/auth/repo"
	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	behaviorrepo "github.com/aegispanel/aegis/internal/module/behavior/repo"
	behaviorsvc "github.com/aegispanel/aegis/internal/module/behavior/service"
	catalogrepo "github.com/aegispanel/aegis/internal/module/catalog/repo"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	commissionrepo "github.com/aegispanel/aegis/internal/module/commission/repo"
	commissionsvc "github.com/aegispanel/aegis/internal/module/commission/service"
	contentrepo "github.com/aegispanel/aegis/internal/module/content/repo"
	contentsvc "github.com/aegispanel/aegis/internal/module/content/service"
	fleetrepo "github.com/aegispanel/aegis/internal/module/fleet/repo"
	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	giftcardrepo "github.com/aegispanel/aegis/internal/module/giftcard/repo"
	giftcardsvc "github.com/aegispanel/aegis/internal/module/giftcard/service"
	idemrepo "github.com/aegispanel/aegis/internal/module/idempotency/repo"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	identityrepo "github.com/aegispanel/aegis/internal/module/identity/repo"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ledgerrepo "github.com/aegispanel/aegis/internal/module/ledger/repo"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifyrepo "github.com/aegispanel/aegis/internal/module/notify/repo"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	orderrepo "github.com/aegispanel/aegis/internal/module/order/repo"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	paymentrepo "github.com/aegispanel/aegis/internal/module/payment/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	promorepo "github.com/aegispanel/aegis/internal/module/promo/repo"
	promosvc "github.com/aegispanel/aegis/internal/module/promo/service"
	reportrepo "github.com/aegispanel/aegis/internal/module/report/repo"
	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
	resellerrepo "github.com/aegispanel/aegis/internal/module/reseller/repo"
	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
	securityrepo "github.com/aegispanel/aegis/internal/module/security/repo"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	settingsrepo "github.com/aegispanel/aegis/internal/module/settings/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	subrepo "github.com/aegispanel/aegis/internal/module/subscription/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	supportrepo "github.com/aegispanel/aegis/internal/module/support/repo"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
	usagerepo "github.com/aegispanel/aegis/internal/module/usage/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	webhookrepo "github.com/aegispanel/aegis/internal/module/webhook/repo"
	webhooksvc "github.com/aegispanel/aegis/internal/module/webhook/service"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/aegispanel/aegis/internal/pkg/jwtx"
	"github.com/aegispanel/aegis/internal/pkg/qqwry"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/redisx"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/hibiken/asynq"
	"go.uber.org/zap"
)

// services 是 serve、worker、admin 子命令共用的业务服务，各模块的互相注入在 buildServices 一处完成。
type services struct {
	settings   *settingssvc.Service
	audit      *auditsvc.Service
	idem       *idemsvc.Service
	identity   *identitysvc.Service
	auth       *authsvc.Service
	notify     *notifysvc.Service
	ledger     *ledgersvc.Service
	catalog    *catalogsvc.Service
	promo      *promosvc.Service
	sub        *subsvc.Service
	payment    *paymentsvc.Service
	order      *ordersvc.Service
	commission *commissionsvc.Service
	giftcard   *giftcardsvc.Service
	security   *securitysvc.Service
	node       *nodesvc.Service
	usage      *usagesvc.Service
	fleet      *fleetsvc.Service
	access     *accesssvc.Service
	content    *contentsvc.Service
	reseller   *resellersvc.Service
	appearance *appearancesvc.Service
	support    *supportsvc.Service
	webhook    *webhooksvc.Service
	report     *reportsvc.Service
	behavior   *behaviorsvc.Service
	// 用户端首页片段的内容（入口页用；首页设置提交后经 settings 的监听清缓存）
	home *customerHome
	// idemFPKey 是幂等请求指纹的 HMAC 密钥（从主密钥派生）
	idemFPKey []byte
	limiter   *ratelimit.Limiter
	// sealer 是封存密钥（节点 CA 私钥的封存在 serve 里用）
	sealer *crypto.Sealer
	queue  *asynq.Client
	// inspector 只读 asynq 的队列统计（系统状态页、worker 的队列指标）
	inspector *asynq.Inspector
	tx        *tx.Manager
	geo       *geoip.Resolver
}

// asynqRedis 给 asynq 的连接参数：与业务客户端同一套解析（redisx.Options），用户名、口令、库号、TLS、超时都同源。
func asynqRedis(cfg *config.Config) (asynq.RedisConnOpt, error) {
	opt, err := redisx.Options(cfg.Redis)
	if err != nil {
		return nil, fmt.Errorf("解析 Redis URL: %w", err)
	}
	return asynq.RedisClientOpt{
		Network:      opt.Network,
		Addr:         opt.Addr,
		Username:     opt.Username,
		Password:     opt.Password,
		DB:           opt.DB,
		DialTimeout:  opt.DialTimeout,
		ReadTimeout:  opt.ReadTimeout,
		WriteTimeout: opt.WriteTimeout,
		PoolSize:     opt.PoolSize,
		TLSConfig:    opt.TLSConfig,
	}, nil
}

// buildServices 构造全部业务服务并完成模块间注入。
func buildServices(r *runtime) (*services, error) {
	cfg := r.cfg
	keys, err := crypto.NewKeys(cfg.Secrets.MasterKey.Reveal())
	if err != nil {
		return nil, fmt.Errorf("主密钥: %w", err)
	}
	sealer, err := keys.Sealer()
	if err != nil {
		return nil, fmt.Errorf("派生封存密钥: %w", err)
	}
	publicIssuer, err := newIssuer(jwtx.Public, cfg.Auth.PublicJWTSecret, cfg.Auth.PublicJWTPreviousSecret, cfg.Auth.AccessTTL)
	if err != nil {
		return nil, fmt.Errorf("用户端 JWT 签发器: %w", err)
	}
	adminIssuer, err := newIssuer(jwtx.Admin, cfg.Auth.AdminJWTSecret, cfg.Auth.AdminJWTPreviousSecret, cfg.Auth.AccessTTL)
	if err != nil {
		return nil, fmt.Errorf("后台 JWT 签发器: %w", err)
	}
	redisOpt, err := asynqRedis(cfg)
	if err != nil {
		return nil, err
	}

	txm := tx.NewManager(r.db)
	limiter := ratelimit.New(r.redis)

	auditSvc, err := auditsvc.New(auditrepo.New(r.db), keys)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	settingsSvc := settingssvc.New(settingsrepo.New(r.db), txm, sealer, r.redis, auditSvc)
	// 站点对外根地址（主域名）：后台可改，空就用配置的 public_base_url；邮件链接、支付回调与回跳、订阅链接兜底、
	// canonical、Telegram webhook、{{siteUrl}}、人机验证来源核对全仓只经 settings 的 SiteURL / SiteURLAliases 读。
	// nginx、证书、节点连面板的地址（UsePdndDist、node_channel.go）只看配置，不跟着变
	settingsSvc.UseSiteURLConfig(cfg.PublicBaseURL, cfg.Env == config.EnvDevelopment)
	idemSvc := idemsvc.New(idemrepo.New(r.db), txm)
	identitySvc := identitysvc.New(identityrepo.New(r.db), txm, settingsSvc, auditSvc, keys, r.redis, limiter, cfg)
	authSvc := authsvc.New(authrepo.New(r.db), txm, r.redis, keys, publicIssuer, adminIssuer, identitySvc, auditSvc,
		authsvc.Config{
			AccessTTL:        cfg.Auth.AccessTTL,
			PublicSessionTTL: cfg.Auth.PublicSessionTTL,
			AdminSessionTTL:  cfg.Auth.AdminSessionTTL,
			AdminIdleTimeout: cfg.Auth.AdminIdleTimeout,
		})

	queue := asynq.NewClient(redisOpt)
	notifySvc, err := notifysvc.New(notifyrepo.New(r.db), txm, keys, settingsSvc, auditSvc, queue)
	if err != nil {
		_ = queue.Close()
		return nil, fmt.Errorf("notify: %w", err)
	}

	ledgerSvc := ledgersvc.New(ledgerrepo.New(r.db), txm, auditSvc)
	catalogSvc := catalogsvc.New(catalogrepo.New(r.db), txm, auditSvc, identitySvc)
	promoSvc := promosvc.New(promorepo.New(r.db), txm, auditSvc)
	paymentSvc := paymentsvc.New(paymentrepo.New(r.db), txm, ledgerSvc, identitySvc, settingsSvc, auditSvc, sealer,
		paymentsvc.Config{
			// 渠道地址允许内网只在开发环境（防 SSRF）
			AllowPrivateHosts: cfg.Env == config.EnvDevelopment,
		})
	subSvc := subsvc.New(subrepo.New(r.db), txm, auditSvc, settingsSvc, catalogSvc, identitySvc, sealer)

	orderSvc := ordersvc.New(orderrepo.New(r.db), txm, catalogSvc, ledgerSvc, promoSvc, subSvc, paymentSvc, identitySvc, idemSvc, auditSvc)
	commissionSvc := commissionsvc.New(commissionrepo.New(r.db), txm, ledgerSvc, settingsSvc, sealer, auditSvc)
	nodeSvc := nodesvc.New(noderepo.New(r.db), txm, auditSvc, r.redis)
	// 节点上报的流量与在线：留档、小时汇总、在线来源在 usage，扣量经 subscription（配额 → 流量包 → 按日用量），
	// 设备键只存 HMAC 摘要；node 编排入账、读计数
	usageSvc := usagesvc.New(usagerepo.New(r.db), subSvc, keys)
	nodeSvc.UseUsage(usageSvc)
	// 节点 CA、在线升级与一键安装在 fleet；服务器事实、会话收发与下载地址经 node 给
	fleetSvc := fleetsvc.New(fleetrepo.New(r.db), txm, auditSvc)
	fleetSvc.UseServers(nodeSvc)
	nodeSvc.UseFleet(fleetSvc)
	// 节点端一键安装：二进制从发布包的 pdnd-dist 目录发，安装脚本里写入面板地址
	fleetSvc.UsePdndDist(cfg.Pdnd.DistDir, cfg.PublicBaseURL)
	nodeSvc.UseIdempotency(idemSvc)
	// 节点访问留证（access_v1）：入账在 access 模块，node 的会话只负责协商与回 ack
	accessSvc := accesssvc.New(accessrepo.New(r.db), txm)
	// 缺省关：后台开关 security.access_evidence 打开以后才向节点声明 access_v1、才入账
	accessSvc.UseSwitches(settingsSvc)
	nodeSvc.UseAccess(accessSvc)
	// 分流规则审计（audit_v1）：审计名登记与命中入账也在 access，没有单独开关（规则带了审计名才计数）
	nodeSvc.UseAudit(accessSvc)
	// IP 归属地（ip2region 离线库）：没放数据文件只记一条 Info、归属地留空；文件在却打不开才 Warn。启动都不受影响
	// IPv6 库同理：缺省路径指向发布包装好的文件，没有这个文件（开发机、旧发布包）只记 Info，IPv6 来源不标归属地
	var geo *geoip.Resolver
	ipv6DB := strings.TrimSpace(cfg.GeoIP.IPv6DB)
	if _, statErr := os.Stat(ipv6DB); ipv6DB != "" && errors.Is(statErr, fs.ErrNotExist) {
		r.log.Info("没有 IPv6 归属地数据文件，IPv6 来源不标归属地", zap.String("ipv6_db", ipv6DB))
		ipv6DB = ""
	}
	if _, statErr := os.Stat(cfg.GeoIP.IPv4DB); errors.Is(statErr, fs.ErrNotExist) || strings.TrimSpace(cfg.GeoIP.IPv4DB) == "" {
		r.log.Info("没有 IP 归属地数据文件，归属地留空", zap.String("ipv4_db", cfg.GeoIP.IPv4DB))
	} else if g, err := geoip.Open(cfg.GeoIP.IPv4DB, ipv6DB, r.log); err != nil {
		r.log.Warn("打开 IP 归属地数据库失败，归属地留空",
			zap.String("ipv4_db", cfg.GeoIP.IPv4DB), zap.String("ipv6_db", cfg.GeoIP.IPv6DB), zap.Error(err))
	} else {
		geo = g
		// 外部 MMDB 兜底库（城市 + ASN）：缺文件只记 Info，打不开才 Warn，都不影响启动
		switch ext, extErr := geoip.OpenExternal(cfg.GeoIP.CityDB, cfg.GeoIP.ASNDB, r.log); {
		case extErr == nil:
			g.UseExternal(ext)
			if info := ext.Info(); info.CityBuilt.IsZero() || info.ASNBuilt.IsZero() {
				r.log.Info("外部 IP 兜底库文件不全，放上后几分钟内自动接上", zap.String("city_db", cfg.GeoIP.CityDB), zap.String("asn_db", cfg.GeoIP.ASNDB))
			}
		case errors.Is(extErr, geoip.ErrNoDatabase):
			r.log.Info("没有配置外部 IP 兜底库，海外与 IPv6 归属地只用 ip2region")
		default:
			r.log.Warn("打开外部 IP 兜底库失败，只用 ip2region",
				zap.String("city_db", cfg.GeoIP.CityDB), zap.String("asn_db", cfg.GeoIP.ASNDB), zap.Error(extErr))
		}
	}
	identitySvc.UseGeo(geo)
	nodeSvc.UseGeo(geo)
	// 分流的「国家/地区」条件按国家从外部城市库导出网段（只算用到的国家、在后台算）；没有城市库时用了这个条件的节点跳过并写原因，
	// 城市库之后才放上的，外部库接上后自动重算下发
	if geo != nil {
		if sets := geoip.NewCountrySets(geo.External(), r.log); sets != nil {
			nodeSvc.UseGeoIPSets(sets)
		}
	}
	subSvc.UseGeo(geo)
	giftcardSvc := giftcardsvc.New(giftcardrepo.New(r.db), txm, auditSvc, idemSvc, catalogSvc, subSvc, ledgerSvc, identitySvc, keys, sealer)
	// 防御中心：名单、模式、拦截事件与统计；判定在进程内，由订阅拉取等入口直接调 Check
	securitySvc := securitysvc.New(securityrepo.New(r.db), auditSvc, limiter)
	securitySvc.UseIPClass(nodeSvc)
	// 内鬼组（名单属 security）：入组时 subscription 换掉他所有订阅的节点身份；拉取与私有 DoH 向 security 问是否在组里
	securitySvc.UseNodeIdentityRotator(subSvc)
	securitySvc.UseSwitches(settingsSvc)
	subSvc.UseInsiderGroup(securitySvc)
	subSvc.UseWatchGroups(securitySvc)
	securitySvc.UseWatchSource(guardWatch{s: subSvc})
	// 纯真库（归属单位，只给后台 IP 画像看）：没放文件只记 Info，文件在却打不开才 Warn，都不影响启动。
	// 归属单位分层：纯真库优先，没有结果再用外部库的 AS 组织名（IPv6 与海外 IPv4）；两样都没有画像该栏为空
	var qq *qqwry.DB
	if p := strings.TrimSpace(cfg.GeoIP.QQWryDB); p != "" {
		if _, statErr := os.Stat(p); errors.Is(statErr, fs.ErrNotExist) {
			r.log.Info("没有纯真库文件，IP 画像的归属单位只用外部库", zap.String("qqwry_db", p))
		} else if q, err := qqwry.Open(p); err != nil {
			r.log.Warn("打开纯真库失败，IP 画像的归属单位只用外部库", zap.String("qqwry_db", p), zap.Error(err))
		} else {
			qq = q
			if geo != nil {
				geo.UseQQWry(q) // 纯真也投一票国家（与 ip2region、外部库多数表决），见 geoip/arbitrate.go
			}
		}
	}
	var ext *geoip.External
	if geo != nil {
		ext = geo.External()
	}
	if qq != nil || ext != nil {
		securitySvc.UseOwner(ownerChain{q: qq, ext: ext})
	}
	if geo != nil {
		securitySvc.UseGeo(guardGeo{r: geo})
	}
	// 异常来源先过人机验证：配置与核对都走 identity 已有的人机验证（与登录、注册同一套服务商与密钥）
	securitySvc.UseChallenger(identitySvc)
	securitySvc.UseRedis(r.redis)
	securitySvc.UseAlerter(guardAlerts{n: notifySvc})
	securitySvc.UseBlockedSubs(guardBlockedSubs{s: subSvc})
	securitySvc.UseFetchSource(guardFetches{s: subSvc})
	// 防御中心「规则审计」：access 的按订阅汇总经 subscription 换成账号
	securitySvc.UseAuditRules(guardAudit{a: accessSvc, s: subSvc})
	securitySvc.UseBehavior(guardFetches{s: subSvc}, identitySvc, guardAccounts{id: identitySvc})
	// 订阅水印：开关在防御设置里，订阅拉取读开关；溯源按标记查回凭据
	securitySvc.UseMarkTracer(guardMarks{s: subSvc})
	securitySvc.UseSharedExitChecker(guardSharedExits{u: usageSvc})
	securitySvc.UseNodeSide(guardNode{n: nodeSvc, d: securitySvc, u: usageSvc, s: subSvc})
	securitySvc.UseCoUseController(guardCoUse{sub: subSvc, node: nodeSvc, usage: usageSvc, settings: settingsSvc, catalog: catalogSvc, auth: authSvc})
	securitySvc.UseCanarySecret(keys.Derive("pandora/hmac/guard-canary/v1", 32))
	securitySvc.UseCanarySubLookup(guardCanarySubs{sub: subSvc, settings: settingsSvc, node: nodeSvc})
	usageSvc.UseTx(txm)
	usageSvc.UseSourceClassifier(securitySvc)
	usageSvc.UseDisconnectFloor(securitySvc)
	securitySvc.UsePaid(orderSvc)
	authSvc.UseLoginObserver(guardSources{g: securitySvc})
	identitySvc.UseRegistrationObserver(guardSources{g: securitySvc})
	subSvc.UseWatermark(securitySvc)
	securitySvc.UseTx(txm)
	// 节点防御（批 4.5b 从 node 迁入）：security 经 DefenseNodes 向 node 要服务器、节点、权限组事实与 IP 情报、自家地址、配置纪元；
	// node 经 Defense 交防御上报与认证来源、取开关与规则包、委托保留期清理。规则包签名私钥与 ECH 私钥用同一个封存器（AAD 不变）
	securitySvc.UseDefenseNodes(nodeSvc)
	securitySvc.UseDefenseSealer(sealer)
	nodeSvc.UseDefense(securitySvc)
	// 外部情报灰名单（DEF-602）：配置不合法直接启动失败，比悄悄不生效好；密钥不进日志。CrowdSec 在 security，公开名单并进 node 的前缀名单刷新
	greyCfg := securitysvc.GreylistConfig{CrowdSecURL: cfg.Defense.Greylist.CrowdSec.URL, CrowdSecKey: cfg.Defense.Greylist.CrowdSec.APIKey.Reveal()}
	for _, l := range cfg.Defense.Greylist.Lists {
		greyCfg.Lists = append(greyCfg.Lists, securitysvc.GreylistList{Name: l.Name, URL: l.URL, Level: l.Level})
	}
	if err := securitySvc.UseGreylist(greyCfg, nil); err != nil {
		return nil, fmt.Errorf("defense.greylist 配置不合法: %w", err)
	}
	nodeSvc.UseGreyLists(greyCfg.Lists)
	// 内容页：发版经 catalog 校验限定套餐、用户端经 subscription 取生效套餐、后台经 identity 显示作者
	contentSvc := contentsvc.New(contentrepo.New(r.db), txm, auditSvc, catalogSvc, subSvc, identitySvc)
	// 外观：插槽更新时间按 settings 的站点时区显示
	appearanceSvc := appearancesvc.New(appearancerepo.New(r.db), txm, auditSvc, settingsSvc)

	// 模块间注入：identity 定义接口，auth、notify 实现；audit 经 identity 显示操作者与资源
	identitySvc.UseSessionRevoker(authSvc)
	identitySvc.UseAdminGuard(authSvc)
	identitySvc.UseStaffGuard(authSvc)
	identitySvc.UseVerificationMailer(notifySvc)
	auditSvc.UseActorDirectory(identitySvc)
	auditSvc.UseResourceLabeler(identitysvc.ResourceUser, identitySvc.UserLabels)
	auditSvc.UseResourceLabeler(catalogsvc.ResourcePlan, catalogSvc.PlanLabels)
	auditSvc.UseResourceLabeler(catalogsvc.ResourcePlanVersion, catalogSvc.PlanVersionLabels)
	// promo 经 identity 取用户组与邮箱、经适配器取 catalog 的在售价格
	promoSvc.UseUsers(identitySvc)
	promoSvc.UseCatalog(promoCatalog{c: catalogSvc})
	// 订阅分发（拉取、链接列表、换链接）：前缀与拉取上限在 settings、主人状态在 identity、限流在 Redis；
	// 可下发线路的来源（UseNodeSource）由 node 模块装配，没装配时生效订阅的拉取回 503
	subSvc.UseDelivery(subsvc.Delivery{
		Settings: settingsSvc,
		Owners:   identityOwnerAdapter{s: identitySvc},
		Hasher:   keys,
		Limiter:  limiter,
		// 订阅附加设置（信息节点、协议前缀）也在 settings；订阅域名分组是 subscription 自己的表
		Extras:          settingsSvc,
		DoHBase:         cfg.Subscription.DoHBaseURL,
		DoHBackupBases:  cfg.Subscription.DoHBackupBaseURLs,
		DNSBackups:      cfg.Subscription.DNSBackupServers,
		DoHLimitPerHour: cfg.Subscription.DoHLimitPerHour,
		Render: render.Options{Singbox: render.SingboxTemplate{
			GeositeURLPrefix: cfg.Subscription.Singbox.GeositeURLPrefix,
			GeoIPURLPrefix:   cfg.Subscription.Singbox.GeoIPURLPrefix,
			BlockAds:         cfg.Subscription.Singbox.BlockAds,
		}},
		BuildTag: appBuildTag(),
	})
	// 订阅域名分数（有效权重 = 基础权重 × 分数）放 Redis，多进程共享；Redis 不可用时按基础权重
	subSvc.UseDomainScores(r.redis)
	// 订阅导入页的打开、点击统计（可选；不接就不统计）
	subSvc.UseImportStats(r.redis)
	// 订阅里影响节点名单的事实变了（开通、续期、换套餐…），提交后推进节点名单纪元
	subSvc.UseRosterNotifier(nodeSvc)
	// 管理员名单归 auth：主人是管理员的订阅拿全部在线节点（授予、取消管理员时 auth 经 identity 推进名单纪元）
	subSvc.UseAdmins(authSvc)
	// 名单与线路：node 经 subscription 取可服务订阅、经 identity 取账号状态与用户组、经 catalog 取版本限速与绑池；
	// 订阅拉取经 node 取线路；identity 改账号状态、用户组后推进名单纪元
	nodeSvc.UseDelivery(subSvc, identitySvc, catalogSvc)
	nodeSvc.UseProxyRotator(subSvc)
	subSvc.UseNodeSource(nodeSvc)
	identitySvc.UseRosterNotifier(nodeSvc)
	// 后台批量运营与风控：订阅条件、当前订阅与拉取日志经 subscription 取；批量生成经 queue 入队；
	// notify 群发经已注入的 Directory（identitySvc）取收件人；后台用户列表/详情/用户组的余额、Telegram 绑定、组引用
	// 分别经 ledger、notify、catalog/promo/node 取。
	identitySvc.UseOpsSubscriptions(subSvc)
	identitySvc.UseOpsNodeAccess(accessSvc)
	identitySvc.UseOpsAuditHits(accessSvc)
	identitySvc.UseOpsOrders(opsOrderAdapter{s: orderSvc})
	identitySvc.UseOpsWallets(opsWalletAdapter{l: ledgerSvc})
	identitySvc.UseOpsTelegram(notifySvc)
	identitySvc.UseOpsGroupUsage(groupUsageAdapter{catalog: catalogSvc, promo: promoSvc, node: nodeSvc})
	identitySvc.UseOpsDefense(opsDefenseAdapter{d: securitySvc})
	identitySvc.UseAccessBlocks(accessBlocksAdapter{s: securitySvc})
	// 溯源页「加入名单」经防御中心写名单
	identitySvc.UseTraceRules(traceRulesAdapter{s: securitySvc})
	identitySvc.UseJobQueue(queue)
	// 溯源总览：identity 经 subscription 取拉取日志的按 IP、按用户聚合
	identitySvc.UseTraceFetches(subSvc)
	// 防御画像的面板侧佐证：同一个 IP 上登录过面板的账号数（审计）
	securitySvc.UseLoginCorroboration(defenseLogins{a: auditSvc})
	nodeSvc.UsePSKDeriver(keys)
	// 权限组与套餐绑池：绑池表归 catalog，池归 node；node 经 catalog 读绑池、经 subscription 读在用版本、经 identity 读用户组名，
	// catalog 发布前、向导绑池时回调 node（发布门禁、锁池）
	nodeSvc.UseCatalog(catalogSvc)
	nodeSvc.UseVersionsInUse(subSvc)
	nodeSvc.UseUserGroups(identitySvc)
	catalogSvc.UsePublishGate(nodeSvc)
	catalogSvc.UsePoolGuard(nodeSvc)
	// 设备数限制：策略存在 settings；后台总览经 subscription、identity、catalog 批量取订阅、邮箱、套餐名；
	// 用户端「我的套餐」的在线设备数经 node 取
	nodeSvc.UseDevices(settingsSvc, subSvc, identitySvc, catalogSvc)
	subSvc.UseOnlineDeviceCounter(nodeSvc)
	// 节点流量周期与时段倍率按站点时区算；ECH 私钥经封存密钥封存
	nodeSvc.UseSiteSettings(settingsSvc)
	nodeSvc.UseECHSealer(sealer)
	// 节点通道的传输优先序存在 settings，建流时经 Welcome 下发
	nodeSvc.UseTransportPolicy(settingsSvc)
	// 渠道到账与线下收款经 order 结算（没注册时入账一律失败）
	paymentSvc.UseSettler(orderSvc)
	// 订单结算时按推荐关系计提佣金（同一结算事务）；同源（审计里共用来源 IP）的佣金转人工复核
	commissionSvc.UseReferrals(identitySvc)
	commissionSvc.UseSourceMatcher(auditSvc)
	orderSvc.UsePaidHook(commissionSvc)
	// 独立节点商品（表属 catalog）：catalog 向 node 取节点名与能不能卖；买家资格、取价与履约由 order 拼 catalog 与 subscription
	catalogSvc.UseSaleNodes(nodeSvc)
	catalogSvc.UseSubscriptionSync(subSvc)
	// 独立节点授权（表属 subscription）：subscription 向 node 取节点事实与推名单纪元，node 的名单与线路向 subscription 读有效授权
	subSvc.UseGrantNodes(nodeSvc)
	nodeSvc.UseNodeGrants(subSvc)
	// 礼品卡：套餐卡「换掉那一份」按 order 的折算退剩余价值；新用户、付费用户两种条件
	giftcardSvc.UsePlanChangeValuer(orderSvc)
	giftcardSvc.UsePaidHistory(orderSvc)
	// 工单：提单人与客服的邮箱、显示名经 identity；
	// 关联订单经 order 校验归属（建单时存下订单号），队列与详情的在用套餐经 subscription 批量读；审计页显示工单号
	supportSvc := supportsvc.New(supportrepo.New(r.db), txm, auditSvc, idemSvc, identitySvc)
	// 实时推送：各属主模块在事务提交后发「什么变了」；serve 与 worker 都要装（到期、关窗、定时发布在 worker 里跑）
	rt := realtime.NewPublisher(r.redis)
	for _, m := range []interface{ UseRealtime(*realtime.Publisher) }{
		settingsSvc, catalogSvc, subSvc, orderSvc, nodeSvc, notifySvc, supportSvc,
	} {
		m.UseRealtime(rt)
	}
	supportSvc.UseOrders(supportOrders{o: orderSvc})
	supportSvc.UsePlanNames(supportPlans{s: subSvc})
	supportSvc.UseSourceIPs(auditSvc)
	// 客服公开回复后，在回复的同一事务里经 notify 给提单人写「工单有新回复」
	supportSvc.UseReplyNotifier(supportReplyNotifier{n: notifySvc})
	// 后台换链接、后台开待付单：在同一事务里经 notify 通知用户（用户 10-21 定；用户端自己换、赠送与线下开单不通知）
	subSvc.UseLinkNotifier(subLinkNotifier{n: notifySvc})
	// 订阅不活跃暂停：策略在 settings、用量在 usage、预告与暂停通知经 notify
	subSvc.UseInactivity(settingsSvc, subInactivityUsage{u: usageSvc}, subInactivityNotifier{n: notifySvc})
	// 后台「调整」表单里的备注是属主账号的后台备注（表归 identity）
	subSvc.UseAdminNotes(identitySvc)
	orderSvc.UsePendingNotifier(orderPendingNotifier{n: notifySvc})
	// 删节点：节点商品下架、授权作废并按剩余天数退到余额，退了款通知用户（C2）
	nodeSvc.UseNodeSales(nodeSales{o: orderSvc})
	orderSvc.UseNodeRefundNotifier(orderNodeRefundNotifier{n: notifySvc})
	auditSvc.UseResourceLabeler(supportsvc.ResourceTicket, supportSvc.TicketLabels)

	// 通知：扫描与公告定向要读用户、套餐、订阅，支付成功通知读最近履约的订单；Telegram webhook 地址由主域名拼出
	notifySvc.UseDirectory(identitySvc)
	notifySvc.UsePlans(catalogSvc)
	notifySvc.UseSubscriptions(subSvc)
	notifySvc.UseOrders(orderSvc)
	notifySvc.UsePayments(paymentSvc)
	// 渠道退款没法自动处理时，payment 经 notify 记进告警中心
	paymentSvc.UseAlerts(notifySvc)
	// 单买节点付了款却没开通、已退回余额时，order 经 notify 记进告警中心
	orderSvc.UseAlerts(notifySvc)
	// 单买节点退款后，这单冻结中的佣金转人工复核（只能作废）
	orderSvc.UseCommissionRefunds(commissionSvc)
	// xb-tg：bot 的 /traffic、/sub 与入群审核经 subscription 取订阅摘要与订阅链接；管理员群组的工单提醒附提单人余额（ledger）；
	// 在管理员群组里回复工单提醒：auth 核对发消息的人仍是可登录的管理员，再以其身份经 support 回复（后台只读时拒绝）
	notifySvc.UseSubscriptionSummaries(subSvc)
	notifySvc.UseSubscribeLinks(notifySubscribeLinks{s: subSvc})
	notifySvc.UseBalances(notifyBalances{l: ledgerSvc})
	notifySvc.UseTicketExtras(identitySvc, ticketIPLocator{r: geo})
	// 收款提醒的邀请人（identity）与今日第几单、今日累计（order）
	notifySvc.UsePaidExtras(identitySvc, orderSvc)
	notifySvc.UseAdmins(authSvc)
	notifySvc.UseTicketReplier(notifyTicketReplier{support: supportSvc, switches: settingsSvc})
	// 工单规则（须等客服回复、自动关闭）在 settings；建单与用户回复时经 notify 往管理员群组排提醒
	supportSvc.UseSettings(settingsSvc)
	supportSvc.UseAdminNotifier(supportAdminNotifier{n: notifySvc})
	supportSvc.UseAttachmentAlerts(supportAttachmentAlerts{n: notifySvc})
	// 节点防御告警（规则包被拒收、断路器、防御层熄火、事件激增）经 notify 往管理员群组排提醒
	securitySvc.UseDefenseAlerts(defenseAlerts{n: notifySvc})
	accessSvc.UseHealthAlerts(accessHealthAlerts{n: notifySvc}, nodeSvc)
	accessSvc.UseOwnAddr(securitySvc) // 自家中转合并：登记在册的自家服务器与「自己的机器」网段的来源并成占位地址
	// 知识库占位变量：站点名与主域名经 settings，订阅链接经 subscription
	contentSvc.UseSite(settingsSvc)
	contentSvc.UseSubscribeLinks(contentSubscribeLinks{s: subSvc})

	// 插件钩子：六个发事件的模块在业务事务里经 webhook 模块写待投递记录，提交后入队 plugin:dispatch；
	// 钩子地址允许 http 与内网只在开发环境（防 SSRF）
	webhookSvc := webhooksvc.New(webhookrepo.New(r.db), txm, auditSvc, idemSvc, sealer, queue,
		webhooksvc.Options{AllowPrivate: cfg.Env == config.EnvDevelopment})
	orderSvc.UseWebhookEvents(webhookSvc)
	subSvc.UseWebhookEvents(webhookSvc)
	identitySvc.UseWebhookEvents(webhookSvc)
	supportSvc.UseWebhookEvents(webhookSvc)
	giftcardSvc.UseWebhookEvents(webhookSvc)
	notifySvc.UseWebhookEvents(webhookSvc)
	// 看板、营收报表与数据巡检：数字一律经各属主模块的聚合读与只读检查；report 只拥有报表调整、按天行为汇总、巡检结果三张表，
	// 巡检告警经 notify 发到管理员群组
	inspector := asynq.NewInspector(redisOpt)
	// 分销：看板待办要数待审申请，所以在 report 之前建（它不依赖 report）
	resellerSvc := resellersvc.New(resellerrepo.New(r.db), txm, auditSvc, resellersvc.Deps{
		PlatformHosts: func(ctx context.Context) ([]string, error) {
			cb, err := settingsSvc.PaymentCallback(ctx)
			if err != nil {
				return nil, err
			}
			hosts := []string{cfg.PublicBaseURL, cfg.Subscription.DoHBaseURL, settingsSvc.NodeURL(ctx), cb.NotifyBaseURL}
			hosts = append(hosts, cfg.Subscription.DoHBackupBaseURLs...)
			hosts = append(hosts, settingsSvc.SiteURLAliases(ctx)...)
			subs := subSvc.DomainBaseURLs(ctx)
			if len(subs) == 0 {
				return nil, subsvc.ErrResellerDomainMissing
			}
			return append(hosts, subs...), nil
		},
		Settings: settingsSvc, Users: identitySvc, Orders: orderSvc, Subs: subSvc, Balances: ledgerSvc, Idem: idemSvc,
		Plans: catalogSvc, Keys: keys, Sealer: sealer,
	})
	reportSvc := reportsvc.New(reportrepo.New(r.db), txm, auditSvc, reportsvc.Deps{
		Settings: settingsSvc, Users: identitySvc, Subscriptions: subSvc, Nodes: nodeSvc, Usage: usageSvc, Ledger: ledgerSvc,
		Orders: orderSvc, Payments: paymentSvc, Plans: catalogSvc, Commissions: commissionSvc, Resellers: resellerSvc, Giftcards: giftcardSvc, Tickets: supportSvc,
		Notices: notifySvc, Activity: auditSvc, Redis: reportRedis{c: r.redis}, Domains: reportDomains{st: settingsSvc, sub: subSvc}, Access: reportAccess{a: accessSvc}, Sites: accessSvc, GeoDBs: reportGeoDBs{geo: geo, qq: qq},
		Queues: reportQueues{in: inspector, rdb: r.redis}, Fallbacks: reportFallbacks{l: limiter, p: rt},
	}, reportsvc.Options{BackupDir: cfg.Backup.Dir})
	reportSvc.UseCache(r.redis)

	// 注册与登录（xb-reg）：注册试用、注销停订阅由 subscription 实现，注销取消待付单由 order 实现，
	// 注销作废佣金与在途提现由 commission 实现，注销解绑 Telegram 由 notify 实现；
	// 邮件链接免密登录读 settings 的开关、发信配置与主域名，经 notify 发信、按邮箱限频
	identitySvc.UseTrialGranter(subSvc)
	identitySvc.UseAccountCloser(subSvc)
	identitySvc.UseOrderCanceller(orderSvc)
	identitySvc.UseCommissionVoider(commissionVoidAdapter{s: commissionSvc})
	ledgerSvc.UseAccountStates(identitySvc)
	identitySvc.UseTelegramUnbinder(notifySvc)
	// 邮件链接登录第 1 步的人机验证由 identity 校验（与注册、找回同一套）
	authSvc.UseMailLink(settingsSvc, notifySvc, identitySvc, limiter)
	// 口令登录（用户端与后台）也走同一套人机验证
	authSvc.UseLoginCaptcha(identitySvc)

	// 后台改了站点设置（站点名等）、订阅附加设置，提交后同步清本进程的入口页快照与订阅拉取快照（serve 单实例，后台的写都在 serve 里）
	settingsSvc.UseSiteChangeListener(appearanceSvc)
	settingsSvc.UseSubscriptionExtrasListener(subSvc)
	// 后台改了主域名，提交后 notify 用新地址重新注册 Telegram webhook（失败只记日志）
	settingsSvc.UseSiteURLChangeListener(notifySvc)
	// 用户端首页片段：站点名等取 appearance 快照，首页设置取 settings、套餐取 catalog；后台保存首页设置后同步清它的缓存
	homeSnap := newCustomerHome(settingsSvc, catalogSvc, appearanceSvc)
	homeSnap.useExtras(nodeSvc, settingsSvc)
	settingsSvc.UseHomeChangeListener(homeSnap)
	// 后台切换访问留证开关，提交后让节点会话重连、按新值重新协商 access_v1（只断控制流，不影响用户连接）
	settingsSvc.UseSwitchChangeListener(accessSwitchListener{node: nodeSvc})
	// 发布开关的账号名单按邮箱找账号、只认 active 账号（identity）
	settingsSvc.UseAccountDirectory(switchAccountDirectory{id: identitySvc})
	// 用户端建单查购买限制（每人未支付订单数、每人订阅数），每次现查 settings
	orderSvc.UsePurchaseLimits(settingsSvc)
	// 建单记下单来源时按后台「客户端识别」规则认客户端，每次现查 settings
	orderSvc.UseOrderSourceRules(settingsSvc)
	// 独立节点、流量加油包的用户端售卖入口看发布开关（release.billing.*，迁移种为关闭）
	orderSvc.UseSwitches(settingsSvc)
	// 分销中心：分销商与申请归 reseller；开、续、退款走 order，订阅列表与换链接走 subscription，设置每次现查 settings；
	// 分销订阅在 App 里的配置名取分销商的品牌名（subscription 的 ResellerBrands 端口）
	subSvc.UseResellerBrands(resellerSvc)
	resellerSvc.UseSessions(authSvc)
	// 数据保留：各模块的保留期清理每次现读后台「数据保留」设置（settings 的 retention 组）
	usageSvc.UseRetention(settingsSvc)
	nodeSvc.UseRetention(settingsSvc)
	securitySvc.UseRetention(settingsSvc)
	subSvc.UseRetention(settingsSvc)
	accessSvc.UseRetention(settingsSvc)
	accessSvc.UseSite(settingsSvc)

	// 装配自检：所有带 Use* 注入的 service 在这里统一检查必需端口（各自的 MissingPorts），缺了就拒绝启动
	if err := checkPorts([]portCheck{
		{"settings", settingsSvc}, {"audit", auditSvc}, {"identity", identitySvc}, {"catalog", catalogSvc},
		{"promo", promoSvc}, {"subscription", subSvc}, {"payment", paymentSvc}, {"order", orderSvc},
		{"commission", commissionSvc}, {"giftcard", giftcardSvc}, {"security", securitySvc}, {"node", nodeSvc}, {"fleet", fleetSvc}, {"support", supportSvc}, {"ledger", ledgerSvc},
		{"notify", notifySvc}, {"report", reportSvc}, {"content", contentSvc},
	}); err != nil {
		_ = queue.Close()
		_ = inspector.Close()
		return nil, err
	}

	return &services{
		settings:   settingsSvc,
		audit:      auditSvc,
		idem:       idemSvc,
		identity:   identitySvc,
		auth:       authSvc,
		notify:     notifySvc,
		ledger:     ledgerSvc,
		catalog:    catalogSvc,
		promo:      promoSvc,
		sub:        subSvc,
		payment:    paymentSvc,
		order:      orderSvc,
		commission: commissionSvc,
		giftcard:   giftcardSvc,
		security:   securitySvc,
		node:       nodeSvc,
		usage:      usageSvc,
		fleet:      fleetSvc,
		access:     accessSvc,
		content:    contentSvc,
		reseller:   resellerSvc,
		appearance: appearanceSvc,
		support:    supportSvc,
		webhook:    webhookSvc,
		report:     reportSvc,
		// 站内行为记录：读总开关（settings），登录着的上报与注销互斥（identity）；别的模块不调它
		behavior:  behaviorsvc.New(behaviorrepo.New(r.db), txm, settingsSvc, identitySvc),
		home:      homeSnap,
		idemFPKey: keys.Derive(crypto.InfoHMACIdempotency, 32),
		limiter:   limiter,
		sealer:    sealer,
		queue:     queue,
		inspector: inspector,
		tx:        txm,
		geo:       geo,
	}, nil
}

func (s *services) close() {
	if s != nil && s.queue != nil {
		_ = s.queue.Close()
	}
	if s != nil && s.inspector != nil {
		_ = s.inspector.Close()
	}
	if s != nil && s.geo != nil {
		s.geo.Close()
	}
}

// newIssuer 用当前密钥与可选的上一代密钥（只验不签）构造签发器。
func newIssuer(domain jwtx.Domain, current, previous config.Secret, ttl time.Duration) (*jwtx.Issuer, error) {
	var prev []byte
	if previous != "" {
		prev = []byte(previous.Reveal())
	}
	return jwtx.NewIssuer(domain, []byte(current.Reveal()), prev, ttl)
}

// portCheck 是装配自检的一项：带 Use* 注入的 service 实现 MissingPorts，返回还没注入的必需端口名。
type portCheck struct {
	name string
	svc  interface{ MissingPorts() []string }
}

// checkPorts 汇总各 service 缺的必需端口；有缺的返回一条列出全部缺口的错误。
func checkPorts(checks []portCheck) error {
	var problems []string
	for _, c := range checks {
		if missing := c.svc.MissingPorts(); len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("%s %v", c.name, missing))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("缺少装配: %s", strings.Join(problems, "; "))
	}
	return nil
}
