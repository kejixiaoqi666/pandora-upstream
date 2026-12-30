import { CSPProvider } from '@base-ui/react/csp-provider'
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query'
import { createContext, useContext, useSyncExternalStore, type ReactNode } from 'react'
import { createApiClient, noContent, type ApiClient, type RefreshPreload } from '../core/api'
import { bootRefreshStale, takeBootRefresh } from '../core/boot-refresh'
import { createQueryClient } from '../core/query'
import { clearSnapshot } from '../core/snapshot-clear'
import { createTokenStore, type AppName, type TokenStore } from '../core/token'
import { ToastProvider } from '../ui/Toast'
import { createInterceptionController, type InterceptionController } from './interception'
import { createChallengeController, type ChallengeController } from './challenge'
import { createSessionTracker, type SessionState, type SessionTracker } from './session'

// ---------------------------------------------------------------------------
// 每个入口一份运行时：两个网关的令牌互不通用，
// 所以 core 不持有单例，由入口在 main.tsx 里建好传进来。
// 访问令牌只在内存；刷新页面后由 session.ts 凭 HttpOnly refresh cookie 恢复。
// 令牌被清空（退出、任一请求 401、其它标签页退出）时一并清掉查询缓存，
// 下一个登录的人看不到上一个人的数据；跨标签页退出由 TokenStore 广播。
// ---------------------------------------------------------------------------
export interface AppRuntime {
  app: AppName
  tokens: TokenStore
  api: ApiClient
  queryClient: QueryClient
  session: SessionTracker
  /** 边缘防护拦截（Cloudflare 质询 / WAF / nginx 限速）的状态：入口挂 InterceptedDialog 订阅它 */
  interception: InterceptionController
  /** 防御中心要求先过人机验证的状态：入口挂 ChallengeDialog 订阅它 */
  challenge: ChallengeController
}

export function createAppRuntime(
  app: AppName,
  options: {
    restoreSession?: boolean
    /** 首帧前那次 refresh 顺带回的首屏数据（见 core/api.ts 的 onRefreshPreload）：入口按自己的 schema 校验后写进查询缓存 */
    onRefreshPreload?: (preload: RefreshPreload, queryClient: QueryClient) => void
  } = {},
): AppRuntime {
  const tokens = createTokenStore(app)
  const queryClient = createQueryClient()
  const refreshLockName = app === 'customer' ? 'pandora-customer-refresh' : 'pandora-admin-refresh'
  const interception = createInterceptionController()
  const challenge = createChallengeController()
  const api = createApiClient({
    tokens,
    requestChallenge: () => challenge.request(),
    refreshLockName,
    // 首帧前 theme-boot.js 已发出的 refresh：开机恢复登录直接用它的响应
    bootRefresh: takeBootRefresh,
    bootRefreshStale,
    onRefreshPreload: options.onRefreshPreload && ((preload) => options.onRefreshPreload?.(preload, queryClient)),
    // 被边缘防护拦下的响应：让入口挂的弹窗提示「刷新页面完成验证」
    onIntercepted: (error) => interception.report(error),
    // 开发构建经 Amp 预览打开时要带上预览的登录 cookie（见选项说明）；正式构建是 false，照旧 omit
    sameOriginCookies: import.meta.env.DEV,
  })
  // 先挂清缓存，再建会话状态：令牌被清时缓存先清掉，界面再跟着换页
  // 后台才有首屏快照（用户端页面带个人数据，不存；存取在 core/snapshot.ts，随后台外框分包走）；令牌清空时快照一并删除
  tokens.subscribe(() => {
    if (tokens.get() === null) {
      queryClient.clear()
      if (app === 'admin') clearSnapshot()
    }
  })
  const session = createSessionTracker({ tokens, refresh: () => api.refreshSession(), restore: options.restoreSession })
  // 会话被拒（refresh 4xx）时令牌本来就是空的、不会触发上面的订阅，快照要在这里删
  if (app === 'admin') {
    const dropIfSignedOut = () => {
      if (session.get() === 'signed-out') clearSnapshot()
    }
    session.subscribe(dropIfSignedOut)
    dropIfSignedOut()
  }
  return { app, tokens, api, queryClient, session, interception, challenge }
}

const RuntimeContext = createContext<AppRuntime | null>(null)

// 入口页 CSP 是 style-src 'self'：Base UI 的 ScrollArea、Select、PasswordField 缺省会在运行时注入 <style>，
// disableStyleElements 关掉注入，它们要的规则已写在 styles/tailwind.css 末尾。
export function RuntimeProvider({ runtime, children }: { runtime: AppRuntime; children: ReactNode }) {
  return (
    <RuntimeContext.Provider value={runtime}>
      <QueryClientProvider client={runtime.queryClient}>
        <CSPProvider disableStyleElements>
          <ToastProvider>{children}</ToastProvider>
        </CSPProvider>
      </QueryClientProvider>
    </RuntimeContext.Provider>
  )
}

export function useRuntime(): AppRuntime {
  const runtime = useContext(RuntimeContext)
  if (!runtime) throw new Error('useRuntime must be used inside <RuntimeProvider>')
  return runtime
}

export const useApi = (): ApiClient => useRuntime().api

/** 登录状态（unknown / signed-in / signed-out / unavailable），见 session.ts。 */
export function useSession(): SessionState {
  const { session } = useRuntime()
  return useSyncExternalStore(session.subscribe, session.get, () => 'unknown')
}

export type { SessionState } from './session'

/** 退出：先凭 refresh cookie 请求后端吊销当前会话（失败也不拦），再清本地令牌。
 *  不带 Bearer：access 过期时也能登出，不会先触发一轮刷新。
 *  清令牌时 TokenStore 会通知其它标签页一起退出。 */
export async function signOut(runtime: AppRuntime): Promise<void> {
  try {
    await runtime.api.post('v1/auth/logout', noContent, { auth: false, withCookies: true })
  } catch {
    // 会话已失效或网络断开：本地照样退出
  }
  runtime.tokens.clear()
}

