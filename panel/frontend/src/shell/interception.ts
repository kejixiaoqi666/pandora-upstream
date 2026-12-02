// ---------------------------------------------------------------------------
// 「请求被安全验证拦截」的状态源。
//
// 面板和门户都挂在 Cloudflare 后面：托管质询、WAF 规则或 nginx 的 limit_req 会直接返回没有
// 我们错误信封的 403 / 429。这时用户的会话通常是好的，只是这一批请求被边缘挡了——正确做法是
// 刷新页面走一遍验证，而不是让他在同一个按钮上反复点。
//
// api.ts 在解析响应时把这类响目标成 ApiError.intercepted；这里把「拦截过了」这件事变成一个
// 可订阅的状态，入口挂一个弹窗。与 reauth 控制器同一种模式：api 在 React 之外创建，弹窗在
// React 之内，用一个可订阅的小仓库接起来。
// ---------------------------------------------------------------------------
import type { ApiError } from '../core/api'

export interface InterceptionController {
  /** api 层在收到被拦截的响应时调用（同一批只记一次：拦截后界面已经不能用，再弹也没意义） */
  report(error: ApiError): void
  /** 是否处于「被拦截」状态 */
  isBlocked(): boolean
  /** 这次拦截带的 Cloudflare Ray ID（没有时为 undefined）：弹窗给用户抄给管理员 */
  ray(): string | undefined
  subscribe(notify: () => void): () => void
  /** 用户选了「刷新页面」或「退出登录」之后清掉状态（刷新会重载页面，退出会换到登录页） */
  clear(): void
}

export function createInterceptionController(): InterceptionController {
  let blocked = false
  let ray: string | undefined
  const listeners = new Set<() => void>()
  const notify = () => listeners.forEach((fn) => fn())

  return {
    report(error) {
      // 只有边缘拦截才算；业务错误（含 401、422）走各自的处理
      if (!error.intercepted || blocked) return
      blocked = true
      ray = error.edgeRay
      notify()
    },
    isBlocked: () => blocked,
    ray: () => ray,
    subscribe(fn) {
      listeners.add(fn)
      return () => {
        listeners.delete(fn)
      }
    },
    clear() {
      if (!blocked) return
      blocked = false
      ray = undefined
      notify()
    },
  }
}
