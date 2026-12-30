import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { parseHash } from '../core/router'
import { installCrashReporter } from '../shell/crash-report'
import { createAppRuntime } from '../shell/runtime'
import { installStaleGuard } from '../shell/stale'
import '../styles/index.css'
import './boot.css'
import './home.css'
import { App } from './App'
import { mailLoginTokenFromHash, quickLoginTokenFromHash, takeInviteFromUrl } from './entry-links'
import { enhanceHome } from './home'
import { ordersPageSchema, PENDING_ORDERS_KEY, SUBSCRIPTIONS_KEY, subscriptionsQuery, subscriptionsSchema } from './queries'
import { preloadScreen } from './screens'
import { preloadShell } from './ShellLoader'

installCrashReporter()
installStaleGuard()

// 地址带着快捷 / 邮件登录令牌时不开机恢复旧会话：免得旧会话的 refresh 与这次登录赛跑，最后令牌与 cookie 不是同一个人。
// 这里只读地址判断，消费令牌仍在 App.tsx
const urlLogin =
  quickLoginTokenFromHash(window.location.hash) !== null || mailLoginTokenFromHash(window.location.hash) !== null
const runtime = createAppRuntime('customer', {
  restoreSession: !urlLogin,
  // 刷新「我的套餐」或订单页时 refresh 顺带回了套餐正文或待支付单（theme-boot.js）：按各自的 schema 校验后直接进缓存，
  // 下面的预取、外框与页面都不再请求；形状不对就丢掉，照旧自己取
  onRefreshPreload: ({ me_subscriptions, pending_orders }, queryClient) => {
    const subs = subscriptionsSchema.safeParse(me_subscriptions)
    if (subs.success) queryClient.setQueryData(SUBSCRIPTIONS_KEY, subs.data)
    const pending = ordersPageSchema.safeParse(pending_orders)
    if (pending.success) queryClient.setQueryData(PENDING_ORDERS_KEY, pending.data)
  },
})
// 落地来源：先同步抓下还没抹掉邀请码的查询串与来路，记录的代码按需加载（不进首屏包），再取邀请码
const landingSeen = { location: { search: window.location.search, hostname: window.location.hostname }, referrer: document.referrer }
const landingAt = Date.now()
void import('./landing')
  .then((m) => m.recordLanding({ ...landingSeen, storage: m.localStore() }, landingAt))
  .catch(() => {})
const invite = takeInviteFromUrl()
// 站内行为记录（后端 behavior）：同样按需加载；落地的查询串用上面在取走邀请码之前抓下的那份
void import('./track/start')
  .then((m) => m.startTracking(runtime, { search: landingSeen.location.search, at: landingAt, invite: invite !== null, urlLogin }))
  .catch(() => {})
enhanceHome()

// 有登录标志的冷启动（多半刷新后还登录着）并行取 Shell 块与当前页的分包，不等开机恢复登录与根组件首次渲染
if (runtime.tokens.hasSessionHint() && !urlLogin) {
  // HTTP/1.1 的连接数少，先让外框下载，避免页面分包排满队列。
  const protocol = (performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming | undefined)?.nextHopProtocol
  preloadShell(protocol === 'h2' || protocol === 'h3' ? preloadScreen(window.location.hash) : undefined)
  // 只在这次恢复登录成功后取套餐，不等外框下载和渲染。页面与外框共用这笔查询。
  const stop = runtime.session.subscribe(() => {
    stop()
    const { path } = parseHash(window.location.hash)
    if (runtime.session.get() === 'signed-in' && (path === '/' || path === '/subs')) {
      void runtime.queryClient.prefetchQuery(subscriptionsQuery(runtime.api))
    }
  })
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App runtime={runtime} invite={invite} />
  </StrictMode>,
)
