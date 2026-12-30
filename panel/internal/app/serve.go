package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"syscall"
	"time"

	appearanceh "github.com/aegispanel/aegis/internal/module/appearance/handler"
	audith "github.com/aegispanel/aegis/internal/module/audit/handler"
	authh "github.com/aegispanel/aegis/internal/module/auth/handler"
	behaviorh "github.com/aegispanel/aegis/internal/module/behavior/handler"
	catalogh "github.com/aegispanel/aegis/internal/module/catalog/handler"
	clientlogh "github.com/aegispanel/aegis/internal/module/clientlog/handler"
	clientlogsvc "github.com/aegispanel/aegis/internal/module/clientlog/service"
	commissionh "github.com/aegispanel/aegis/internal/module/commission/handler"
	contenth "github.com/aegispanel/aegis/internal/module/content/handler"
	fleeth "github.com/aegispanel/aegis/internal/module/fleet/handler"
	giftcardh "github.com/aegispanel/aegis/internal/module/giftcard/handler"
	idemh "github.com/aegispanel/aegis/internal/module/idempotency/handler"
	identityh "github.com/aegispanel/aegis/internal/module/identity/handler"
	ledgerh "github.com/aegispanel/aegis/internal/module/ledger/handler"
	nodeh "github.com/aegispanel/aegis/internal/module/node/handler"
	notifyh "github.com/aegispanel/aegis/internal/module/notify/handler"
	orderh "github.com/aegispanel/aegis/internal/module/order/handler"
	paymenth "github.com/aegispanel/aegis/internal/module/payment/handler"
	promoh "github.com/aegispanel/aegis/internal/module/promo/handler"
	realtimeh "github.com/aegispanel/aegis/internal/module/realtime/handler"
	reporth "github.com/aegispanel/aegis/internal/module/report/handler"
	resellerh "github.com/aegispanel/aegis/internal/module/reseller/handler"
	securityh "github.com/aegispanel/aegis/internal/module/security/handler"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	settingsh "github.com/aegispanel/aegis/internal/module/settings/handler"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subh "github.com/aegispanel/aegis/internal/module/subscription/handler"
	supporth "github.com/aegispanel/aegis/internal/module/support/handler"
	usageh "github.com/aegispanel/aegis/internal/module/usage/handler"
	webhookh "github.com/aegispanel/aegis/internal/module/webhook/handler"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/redisx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/aegispanel/aegis/internal/pkg/webapp"
	"github.com/aegispanel/aegis/web"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

var ginReleaseOnce sync.Once

func newServeCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "启动用户端与管理 HTTP 服务",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(cmd.Context(), *configPath)
		},
	}
}

func runServe(ctx context.Context, configPath string) error {
	r, err := openRuntime(ctx, configPath)
	if err != nil {
		return err
	}
	defer r.close()

	svc, err := buildServices(r)
	if err != nil {
		return err
	}
	defer svc.close()

	reg, err := newMetricsRegistry(r)
	if err != nil {
		return err
	}
	httpm := metrics.NewHTTP(reg)

	nodeCh, err := setupNodeChannel(ctx, r, svc, reg)
	if err != nil {
		return err
	}

	svc.report.UseRuntimeDiagnostics(reportRuntime{reg: reg, started: time.Now(), sessions: nodeCh.sessions})

	// 单实例 SSE 连接总上限，超出回 503。
	const maxSSEStreams = 10000
	hub := realtime.NewHub(r.redis, r.log, maxSSEStreams)
	svc.report.UseStreams(hub)

	publicEng, adminEng, opsEng := newEngines(r, svc, hub, httpm)

	publicSrv := newHTTPServer(r.cfg.HTTP.Public, publicEng)
	adminSrv := newHTTPServer(r.cfg.HTTP.Admin, adminEng)
	httpSrvs := map[string]*http.Server{"用户端": publicSrv, "管理": adminSrv}
	// 本机运维套接字：配了才监听。超时与请求头上限沿用后台的；Addr 用不上，监听的是套接字（listenOpsSocket）
	opsSocket := r.cfg.HTTP.Ops.Socket
	var opsSrv *http.Server
	if opsSocket != "" {
		opsSrv = newHTTPServer(r.cfg.HTTP.Admin, opsEng)
		httpSrvs["本机运维"] = opsSrv
	}

	var pprofSrvs []*http.Server
	if addr := r.cfg.HTTP.Public.PprofAddr; addr != "" {
		pprofSrvs = append(pprofSrvs, startPprofServer(addr))
	}
	if addr := r.cfg.HTTP.Admin.PprofAddr; addr != "" && addr != r.cfg.HTTP.Public.PprofAddr {
		pprofSrvs = append(pprofSrvs, startPprofServer(addr))
	}

	var metricsSrv *http.Server
	if addr := r.cfg.Observability.MetricsAddr; addr != "" {
		metricsSrv = metrics.NewServer(addr, reg)
	}

	r.log.Info("serve started",
		zap.String("public", r.cfg.HTTP.Public.Addr),
		zap.String("admin", r.cfg.HTTP.Admin.Addr),
		zap.String("ops_socket", opsSocket),
		zap.String("node_grpc", r.cfg.GRPC.Node.Addr),
		zap.String("metrics", r.cfg.Observability.MetricsAddr),
	)

	g, gctx := errgroup.WithContext(ctx)

	// 开关缓存按纪元失效：监听变更，随 gctx 结束（监听端口失败也会收尾）
	g.Go(func() error {
		svc.settings.WatchSwitches(gctx)
		return nil
	})

	// 防御中心：落库、重读名单、清保留期；只在 serve 里跑（判定在这里）
	g.Go(func() error {
		svc.security.Run(gctx)
		return nil
	})

	// 系统状态的不可用项每 5 分钟评估一次进告警中心；放 serve 不放 worker：worker 停了正是要报的事
	g.Go(func() error {
		svc.report.RunSystemAlerts(gctx)
		return nil
	})

	g.Go(func() error {
		ln, err := listenHTTP(gctx, publicSrv.Addr)
		if err != nil {
			return fmt.Errorf("用户端 HTTP 监听: %w", err)
		}
		if err := publicSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("用户端 HTTP 监听: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		ln, err := listenHTTP(gctx, adminSrv.Addr)
		if err != nil {
			return fmt.Errorf("管理 HTTP 监听: %w", err)
		}
		if err := adminSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("管理 HTTP 监听: %w", err)
		}
		return nil
	})
	if opsSrv != nil {
		g.Go(func() error {
			ln, err := listenOpsSocket(opsSocket)
			if err != nil {
				return fmt.Errorf("本机运维套接字监听 (%s): %w", opsSocket, err)
			}
			// Serve 返回时关掉监听，套接字文件随之删掉；已经在停机时它立刻返回 ErrServerClosed
			if err := opsSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("本机运维套接字服务 (%s): %w", opsSocket, err)
			}
			return nil
		})
	}
	nodeCh.run(gctx, g.Go)
	for _, ps := range pprofSrvs {
		pprofSrv := ps
		g.Go(func() error {
			if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("pprof 监听 (%s): %w", pprofSrv.Addr, err)
			}
			return nil
		})
	}
	if metricsSrv != nil {
		g.Go(func() error {
			if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("指标监听 (%s): %w", metricsSrv.Addr, err)
			}
			return nil
		})
	}

	g.Go(func() error {
		<-gctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		// 先让 SSE 长连接全部结束，否则 HTTP Shutdown 会一直等它们到超时
		hub.Close()
		// 节点会话错峰重连要约 12 秒发完，给它 15 秒，剩下的留给 HTTP
		nodeCtx, nodeCancel := context.WithTimeout(shutCtx, 15*time.Second)
		nodeCh.shutdown(nodeCtx, r.log)
		nodeCancel()
		// 几个监听并发排空：一个拖到超时，别的在途请求照样等得到
		var wg sync.WaitGroup
		for name, srv := range httpSrvs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := srv.Shutdown(shutCtx); err != nil {
					r.log.Warn("关闭 HTTP", zap.String("server", name), zap.Error(err))
				}
			}()
		}
		wg.Wait()
		for _, ps := range pprofSrvs {
			if err := ps.Shutdown(shutCtx); err != nil {
				r.log.Warn("关闭 pprof", zap.String("addr", ps.Addr), zap.Error(err))
			}
		}
		if metricsSrv != nil {
			if err := metricsSrv.Shutdown(shutCtx); err != nil {
				r.log.Warn("关闭指标服务", zap.Error(err))
			}
		}
		return nil
	})

	if err := g.Wait(); err != nil {
		return err
	}
	return nil
}

func newHTTPServer(sc config.HTTPServer, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              sc.Addr,
		Handler:           h,
		ReadHeaderTimeout: sc.ReadHeaderTimeout,
		ReadTimeout:       sc.ReadTimeout,
		WriteTimeout:      sc.WriteTimeout,
		IdleTimeout:       sc.IdleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// httpSendBuffer 是用户端、后台监听上每条连接的发送缓冲（SO_SNDBUF，内核按两倍记）。两个监听只连本机的 nginx，
// 回环上几百 KB 就跑得满；不设时内核按 tcp_wmem 自动调大，面板机上那个上限被调到 128MB，nginx 读得慢时
// 每条大响应（节点端二进制）都在 serve 的 cgroup 里积几 MB 到几十 MB 套接字内存（12-12：36 台同时下载，320MB，OOM）。
// 设了之后内核不再自动调这条连接，50 条同时下载最多积约 25MB。
const httpSendBuffer = 256 << 10

// listenHTTP 建用户端、后台的 TCP 监听：在监听套接字上设 SO_SNDBUF，accept 出来的连接照样继承（同 nginx 的 listen sndbuf=）。
func listenHTTP(ctx context.Context, addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, httpSendBuffer)
		}); err != nil {
			return err
		}
		return serr
	}}
	return lc.Listen(ctx, "tcp", addr)
}

// maxHeaderBytes 是请求头总量上限（Go 缺省 1 MiB）。前面的 nginx 单行头最多 8 KiB、共 4 块，
// 正常请求（含 refresh cookie 与 Authorization）远小于它；这里收紧是防绕过 nginx 直连回环端口时的大头。
const maxHeaderBytes = 64 << 10

// newEngines 建用户端、后台与本机运维套接字三个引擎并挂上各模块路由。
// 引擎级顺序：基础中间件（请求号、日志、指标、恢复、错误、安全头、并发、超时）→（后台）只读门 → 鉴权 → 域守卫；
// 限流、登录要求、幂等、开关是路由级，由各模块从 Kit 取；后台不分权限，登录了就是管理员。
// 本机运维的引擎（ops_socket.go）没有鉴权这一段，只读门照后台的算；配了 http.ops.socket 才有监听。
func newEngines(r *runtime, svc *services, hub *realtime.Hub, httpm *metrics.HTTP) (publicEng, adminEng, opsEng *gin.Engine) {
	settingsH := settingsh.New(svc.settings)
	authH := authh.New(svc.auth, svc.limiter, authOptions(r.cfg))
	authH.UseAPITokens(svc.auth)
	idemH := idemh.New(svc.idem, svc.idemFPKey)
	// 套餐列表的可服务节点数由 node 数、生效订阅数由 subscription 数（catalog 不依赖这两个模块）
	catalogH := catalogh.New(svc.catalog)
	catalogH.UseNodeCounter(svc.node)
	catalogH.UseSubscriptionCounter(svc.sub)
	notifyH := notifyh.New(svc.notify)
	notifyH.UseLimiter(svc.limiter)
	kit := route.Kit{
		RequireAuth: authH.RequireAuth(),
		Idempotency: idemH.Middleware,
		Switch:      settingsH.Switch,
		Guard:       siteGuard(svc.security),
	}
	subH := subh.New(svc.sub, svc.limiter, r.cfg.RateLimit.IPPerMin)
	subH.UseGuard(svc.security)
	orderH := orderh.New(svc.order, svc.limiter)
	// 用户端冷启动的 refresh 顺带回首屏数据，省一轮往返（auth/handler/preload.go）：
	// 停在「我的套餐」时回套餐，停在订单页时回待支付单
	authH.UsePreload(authh.PreloadSubscriptions, subH.MySubscriptions)
	authH.UsePreload(authh.PreloadPendingOrders, orderH.MyPendingOrders)
	// 订阅导入页是用户端产物里的 import.html（前端 vite --mode import 构建，webapp 不下发它）；
	// 没构建的二进制里没有，浏览器打开订阅链接就和 App 一样拿到配置
	if shell, err := fs.ReadFile(web.CustomerApp, "import.html"); err != nil {
		r.log.Info("没有嵌入订阅导入页，浏览器打开订阅链接时直接回配置", zap.Error(err))
	} else if err := subH.UseImportPage(shell); err != nil {
		r.log.Error("嵌入的订阅导入页不能用", zap.Error(err))
	}
	// 分销礼品卡的公共兑换页同理是用户端产物里的 redeem.html（vite --mode redeem）；没构建时 GET /redeem 回 404
	resellerH := resellerh.New(svc.reseller, svc.limiter)
	if shell, err := fs.ReadFile(web.CustomerApp, "redeem.html"); err != nil {
		r.log.Info("没有嵌入礼品卡兑换页", zap.Error(err))
	} else if err := resellerH.UseRedeemPage(shell); err != nil {
		r.log.Error("嵌入的礼品卡兑换页不能用", zap.Error(err))
	}
	// 分销商分站页同理是 shop.html（vite --mode shop）；没构建时 GET /shop 回 404
	if shell, err := fs.ReadFile(web.CustomerApp, "shop.html"); err != nil {
		r.log.Info("没有嵌入分销分站页", zap.Error(err))
	} else if err := resellerH.UseShopPage(shell); err != nil {
		r.log.Error("嵌入的分销分站页不能用", zap.Error(err))
	}
	mods := []route.Module{
		settingsH,
		audith.New(svc.audit),
		identityh.New(svc.identity, svc.limiter, r.cfg.RateLimit.AuthPerMin),
		authH,
		notifyH,
		ledgerh.New(svc.ledger),
		catalogH,
		promoh.New(svc.promo),
		subH,
		nodeh.New(svc.node),
		fleeth.New(svc.fleet),
		usageh.New(svc.usage),
		paymenth.New(svc.payment, svc.limiter),
		orderH,
		giftcardh.New(svc.giftcard, svc.limiter),
		securityh.New(svc.security, svc.limiter),
		commissionh.New(svc.commission),
		contenth.New(svc.content),
		resellerH,
		appearanceh.New(svc.appearance),
		supporth.New(svc.support, svc.limiter),
		webhookh.New(svc.webhook),
		reporth.New(svc.report),
		realtimeh.New(hub, r.cfg.Auth.AccessTTL),
		clientlogh.New(clientlogsvc.New(), svc.limiter),
		behaviorh.New(svc.behavior, svc.limiter),
	}

	domainRoles := newDomainRoles(svc.settings, svc.sub, r.cfg.Subscription.DoHBaseURL)
	svc.sub.OnDomainsChanged(domainRoles.invalidate)
	roles := domainrole.Middleware(domainRoles.hosts, httpx.NoRoute)
	publicEng = newEngine(r, r.cfg.HTTP.Public, httpm.Middleware("public"),
		shopHost(svc.reseller.ShopHost, svc.sealer),
		authH.Authenticate(authn.AudiencePublic),
		authH.DomainGuard(authn.AudiencePublic),
		requireIPv4(svc.security),
		roles,
	)
	adminEng = newEngine(r, r.cfg.HTTP.Admin, httpm.Middleware("admin"),
		settingsH.AdminWritesGate(),
		authH.Authenticate(authn.AudienceAdmin),
		authH.DomainGuard(authn.AudienceAdmin),
		// AI 运维令牌（经 POST /v1/mcp 转进来的请求）只能调令牌闸放行的接口
		authH.APITokenGate(),
		roles,
	)
	// 后台进了只读模式，本机入口的写同样拒：它能做的不比登录的管理员多
	opsEng = newOpsEngine(r, httpm.Middleware("ops"), settingsH.AdminWritesGate())
	// 前端页面：用户端与后台各自的构建产物挂在各自引擎的 / 与 /assets/*；
	// 开了人机验证时两个入口页的 CSP 都按设置追加那一家的来源（用户端的注册、找回、登录，后台的登录都要用）；
	// 两个入口页的 <title>、描述与图标按站点名（系统设置）和生效主题的标语改写、图标用内置缺省（appearance 的进程内快照，不每次查库）；
	// 用户端入口页还在 #root 前插入首页片段（customer_home.go，进程内快照）
	webapp.Mount(publicEng, web.CustomerApp, webapp.WithExtraSources(customerCaptchaCSP(svc.settings)),
		webapp.WithIndexMeta(appearanceh.IndexMeta(svc.appearance, appearanceh.PageCustomer)),
		webapp.WithHome(svc.home.Home))
	webapp.Mount(adminEng, web.AdminApp, webapp.WithExtraSources(adminCaptchaCSP(svc.settings)),
		webapp.WithIndexMeta(appearanceh.IndexMeta(svc.appearance, appearanceh.PageAdmin)))
	// robots.txt：用户端只看收录开关，后台恒为整站 Disallow；正文都固定、不含任何路径前缀
	robots := appearanceh.Robots(svc.appearance)
	publicEng.GET("/robots.txt", robots)
	publicEng.HEAD("/robots.txt", robots)
	adminRobots := appearanceh.RobotsDenyAll()
	adminEng.GET("/robots.txt", adminRobots)
	adminEng.HEAD("/robots.txt", adminRobots)
	// 没匹配任何路由的请求记进探测路径统计（G8）：只留净化后的路径与客户端类别，回应照旧。
	// 旧版订阅地址（开关开着的 GET）先从这里截走：它不注册成路由，关着时与没注册的路径完全一样（subscription/handler/legacy.go）
	publicEng.NoRoute(subH.LegacyNoRoute(func(c *gin.Context) {
		meta := reqmeta.From(c.Request.Context())
		svc.security.NoteProbe(c.Request.Context(), meta.IP, meta.UserAgent, c.Request.URL.Path)
		httpx.NoRoute(c)
	})...)
	publicV1 := publicEng.Group("/v1")
	adminV1 := adminEng.Group("/v1")
	opsV1 := opsEng.Group("/v1")
	for _, m := range mods {
		m.RegisterPublic(publicV1, kit)
		m.RegisterAdmin(adminV1, kit)
		if rm, ok := m.(route.RootModule); ok {
			rm.RegisterRoot(publicEng)
		}
		if om, ok := m.(route.OpsModule); ok {
			om.RegisterOps(opsV1)
		}
	}
	// 开发构建（-tags dev）且 env=development 时挂 /__dev；正式构建里是空函数（dev_off.go）
	mountDev(r, svc, publicEng, adminEng)
	// AI 运维（MCP）入口最后挂：它列出的接口表就是这一刻后台引擎上的全部路由
	mountMCP(adminEng, svc.auth, settingsH.Switch(settingssvc.SwitchReleaseAdminMCP), r.log)
	return publicEng, adminEng, opsEng
}

// authOptions 是 auth handler 的选项：refresh cookie 只在生产带 Secure（本机开发走 http）。
func authOptions(cfg *config.Config) authh.Options {
	return authh.Options{AuthPerMin: cfg.RateLimit.AuthPerMin, SecureCookie: cfg.IsProduction()}
}

// healthzResponse 是 /healthz 的响应：进程活着。
type healthzResponse struct {
	Status string `json:"status"`
}

// readyzResponse 是 /readyz 的响应：PG 与 Redis 都 ping 得通。
type readyzResponse struct {
	Status string `json:"status"`
}

func newEngine(r *runtime, sc config.HTTPServer, metricsMW gin.HandlerFunc, extra ...gin.HandlerFunc) *gin.Engine {
	if r.cfg.Env != config.EnvDevelopment {
		ginReleaseOnce.Do(func() { gin.SetMode(gin.ReleaseMode) })
	}

	e := gin.New()
	// 错方法回 405 信封（gin 先写 Allow 头），不再落到 NoRoute 的 404；只开开关不挂 NoMethod 时 gin 回纯文本。
	e.HandleMethodNotAllowed = true
	// 不做尾斜杠跳转：后台挂在 nginx 的前缀下，gin 跳转的 Location 不带前缀，会把浏览器带到用户端。多一个斜杠就是 404。
	e.RedirectTrailingSlash = false

	// 两个监听只绑回环，前面是 nginx：只信 nginx 覆写的 X-Real-IP，不解析 X-Forwarded-For 链。
	e.TrustedPlatform = "X-Real-IP"
	if err := e.SetTrustedProxies(nil); err != nil {
		panic(err) // nil 列表不会出错
	}

	e.Use(
		httpx.RequestID(r.log),
		httpx.OpsMark(r.cfg.Secrets.OpsToken.Reveal()),
		httpx.AccessLog(),
		metricsMW,
		httpx.Recovery(),
		httpx.Errors(),
		httpx.SecurityHeaders(r.cfg.IsProduction()),
		httpx.Concurrency(sc.MaxConcurrency, isStream),
		httpx.Timeout(sc.RequestTimeout, isStream),
	)
	e.Use(extra...)

	e.GET("/healthz", func(c *gin.Context) {
		httpx.OK(c, healthzResponse{Status: "ok"})
	})
	e.GET("/readyz", func(c *gin.Context) {
		readyCtx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := r.db.Ping(readyCtx); err != nil {
			httpx.Fail(c, errs.Wrap(errs.Unavailable, err))
			return
		}
		if err := redisx.Ping(readyCtx, r.redis); err != nil {
			httpx.Fail(c, errs.Wrap(errs.Unavailable, err))
			return
		}
		httpx.OK(c, readyzResponse{Status: "ok"})
	})
	e.NoRoute(httpx.NoRoute)
	e.NoMethod(httpx.NoMethod)

	return e
}

// isStream 认出 SSE 端点（public、admin 都是 /v1/events），用于请求超时与并发名额豁免。
// 按匹配到的路由模板判，未注册的路径（FullPath 为空）不会被豁免。
func isStream(c *gin.Context) bool {
	return c.FullPath() == "/v1/events"
}

// startPprofServer 在独立回环地址上暴露 net/http/pprof，不使用 DefaultServeMux。
func startPprofServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
}

// siteGuard 是防御中心对网站入口的判定：命中且处于拦截模式时回统一的「操作太频繁」，不说明是哪条规则；监控模式只记录、照常放行。
func siteGuard(g *securitysvc.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		meta := reqmeta.From(ctx)
		switch g.Check(ctx, securitysvc.ScopeSite, meta.IP, meta.UserAgent, "") {
		case securitysvc.DecisionChallenge:
			httpx.Fail(c, errs.New(errs.CaptchaRequired))
			c.Abort()
			return
		case securitysvc.DecisionPass:
		default:
			httpx.Fail(c, errs.Newf(errs.RateLimited, "操作太频繁，请稍后再试"))
			c.Abort()
			return
		}
		c.Next()
	}
}
