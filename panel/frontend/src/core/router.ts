import { useMemo, useSyncExternalStore } from 'react'

// ---------------------------------------------------------------------------
// 为什么是 hash：网关只下发 / 与 /assets/*，其它路径一律 404、不回退入口；
// public 网关根下还有订阅通配 /{prefix}/{token}，任何两段式路径都会撞上它。
// 所以页面地址全部在 # 之后：#/orders?status=paid、#/quick-login/<token>。
// 真相在 location.hash 上，不另存 React 状态。
// ---------------------------------------------------------------------------
interface HashLocation {
  /** 以 / 开头、无尾斜杠（根除外）的路径，如 /users/abc。 */
  path: string
  query: URLSearchParams
}

function normalize(path: string): string {
  const withSlash = path.startsWith('/') ? path : `/${path}`
  return withSlash.length > 1 ? withSlash.replace(/\/+$/, '') || '/' : withSlash
}

export function parseHash(hash: string): HashLocation {
  const raw = hash.startsWith('#') ? hash.slice(1) : hash
  const q = raw.indexOf('?')
  const path = q < 0 ? raw : raw.slice(0, q)
  return { path: normalize(path), query: new URLSearchParams(q < 0 ? '' : raw.slice(q + 1)) }
}

export type RouteQuery = Record<string, string | number | boolean | null | undefined>

/** 拼 <a href>：href('/users/abc', { tab: 'orders' }) → '#/users/abc?tab=orders'。 */
export function href(path: string, query?: RouteQuery): string {
  const params = new URLSearchParams()
  for (const [name, value] of Object.entries(query ?? {})) {
    if (value !== undefined && value !== null && value !== '') params.set(name, String(value))
  }
  const search = params.toString()
  return `#${normalize(path)}${search ? `?${search}` : ''}`
}

/** 切页；replace=true 不留历史记录（登录后跳转、筛选条件回写地址）。两种方式都会触发 hashchange。 */
export function navigate(path: string, options: { query?: RouteQuery; replace?: boolean } = {}): void {
  const target = href(path, options.query)
  replacedTo = options.replace ? target : null
  if (options.replace) window.location.replace(target)
  else window.location.hash = target
}

// hashchange 分不出是新开一条记录还是替换了当前这条：替换跳转记下目标，外框数「应用内走了几步」时据此不加一
let replacedTo: string | null = null

/** 当前地址是不是最近一次 navigate(…, { replace: true }) 换来的；问一次就清掉 */
export function takeReplaced(): boolean {
  const hit = replacedTo !== null && replacedTo === window.location.hash
  replacedTo = null
  return hit
}

/**
 * 模式匹配：'/users/:id' 对 '/users/abc' 得 { id: 'abc' }；段数不同或字面段不等得 null。
 * 参数值已做 URI 解码，解码失败（畸形 %）按不匹配处理。
 */
export function matchPath(pattern: string, path: string): Record<string, string> | null {
  const want = normalize(pattern).split('/')
  const got = normalize(path).split('/')
  if (want.length !== got.length) return null
  const params: Record<string, string> = {}
  for (let i = 0; i < want.length; i++) {
    const w = want[i]!
    const g = got[i]!
    if (w.startsWith(':')) {
      if (g === '') return null
      try {
        params[w.slice(1)] = decodeURIComponent(g)
      } catch {
        return null
      }
    } else if (w !== g) {
      return null
    }
  }
  return params
}

/** 离开前的拦截：要拦就自己把地址退回去并回 true。同一时刻最多一个（设置页的保存条） */
let leaveGuard: (() => boolean) | null = null

export function setLeaveGuard(guard: () => boolean): () => void {
  leaveGuard = guard
  return () => {
    if (leaveGuard === guard) leaveGuard = null
  }
}

/**
 * 拦截放在这里而不是另挂一个监听：浏览器对直接发到 window 的事件按登记先后触发，不先走捕获阶段，
 * 后挂的监听跑到时页面已经换掉了。第一个订阅者拦下后地址已退回，其余订阅者读到的还是原地址，不会重画。
 */
export function subscribeHash(notify: () => void): () => void {
  const onHash = () => {
    if (!leaveGuard?.()) notify()
  }
  window.addEventListener('hashchange', onHash)
  return () => window.removeEventListener('hashchange', onHash)
}

const readHash = () => window.location.hash

export function useHashLocation(): HashLocation {
  const hash = useSyncExternalStore(subscribeHash, readHash, () => '')
  return useMemo(() => parseHash(hash), [hash])
}
