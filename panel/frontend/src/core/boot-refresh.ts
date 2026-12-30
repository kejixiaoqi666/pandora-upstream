// ---------------------------------------------------------------------------
// 首帧前发出的 refresh：已登录的冷启动由 theme-boot.js 先发 POST v1/auth/refresh（不读响应），
// 把 Promise<Response> 挂在 window.__pandoraBootRefresh 上；这里取走一次交给 api.ts，
// 之后返回 null，后面的 refresh 照常自己发。响应体只由 api.ts 解析，令牌照旧只在内存。
// ---------------------------------------------------------------------------

const BOOT_REFRESH_KEY = '__pandoraBootRefresh'

/** 取走首帧前发出的 refresh（只取一次）；没有就返回 null。 */
export function takeBootRefresh(): Promise<Response> | null {
  if (typeof window === 'undefined') return null
  const holder = window as unknown as Record<string, unknown>
  const pending = holder[BOOT_REFRESH_KEY]
  if (!(pending instanceof Promise)) return null
  delete holder[BOOT_REFRESH_KEY]
  return pending as Promise<Response>
}

/** 首帧前那次 refresh 发出以后，别的标签页登录或退出过（theme-boot.js 在听）：响应可能是上一个人的，要丢掉。 */
export function bootRefreshStale(): boolean {
  if (typeof window === 'undefined') return false
  const check = (window as unknown as Record<string, unknown>).__pandoraBootRefreshStale
  return typeof check === 'function' && (check as () => unknown)() === true
}
