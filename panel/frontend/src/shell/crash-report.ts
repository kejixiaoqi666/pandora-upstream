import { resolveApiUrl } from '../core/api'
import { isChunkLoadError } from './chunk-error'

// ---------------------------------------------------------------------------
// 前端报错上报：三个错误边界（RootBoundary、ShellLoader、ScreenFrame）接住的渲染错误，
// 加全局的 error 与 unhandledrejection，发到本入口的 POST v1/client-errors，服务端脱敏后写进 serve.log，
// 每天巡检按消息与浏览器出「前端报错排行」（prod-ops 的 check.sh）。
// 只发报错本身与 hash 路由的固定词：不带地址的查询串、不带令牌段、不带请求数据；服务端还会再脱敏一遍。
// 每个页面最多发 5 条、同样的报错只发一次；发不出去就算了，不重试、不打扰用户。
// 分包取不到（发了新版本）不报：那是自动刷新管的，不是崩溃。
// ---------------------------------------------------------------------------

export type CrashSource = 'root' | 'shell' | 'screen' | 'error' | 'unhandledrejection'

/** 与 Go clientlog/handler 的 clientErrorRequest 一致 */
export interface CrashPayload {
  source: CrashSource
  name: string
  message: string
  stack: string
  page: string
}

const MAX_PER_PAGE = 5
const MAX_MESSAGE = 1000
const MAX_STACK = 4000

/** hash 路由只留第一段的模块名（与 Go clientlog 的 Page 同口径），后面各段（编号、令牌、子页）换成 :x，去掉查询 */
export function pageRoute(hash: string): string {
  const path = hash.replace(/^#/, '').split('?')[0] ?? ''
  const segs = path.split('/').filter(Boolean).slice(0, 6)
  if (segs.length === 0) return '/'
  return '/' + segs.map((s, i) => (i === 0 && /^[a-z]{1,12}(?:-[a-z]{1,12}){0,3}$/.test(s) ? s : ':x')).join('/')
}

/** 把任意抛出物整理成上报体；不是 Error 的对象只记类型名，不序列化内容（可能带个人数据） */
export function crashPayload(source: CrashSource, thrown: unknown, hash: string): CrashPayload {
  let name: string = typeof thrown
  let message = ''
  let stack = ''
  if (thrown instanceof Error) {
    name = thrown.name
    message = thrown.message
    stack = thrown.stack ?? ''
  } else if (typeof thrown === 'string') {
    message = thrown
  } else if (thrown !== null && typeof thrown === 'object') {
    name = thrown.constructor?.name || 'Object'
  } else {
    message = String(thrown)
  }
  return {
    source,
    name: name.slice(0, 200),
    message: message.slice(0, MAX_MESSAGE),
    stack: stack.slice(0, MAX_STACK),
    page: pageRoute(hash),
  }
}

/** 带去重与每页上限的上报函数；send 由调用方给（测试里换成假的） */
export function createCrashReporter(send: (p: CrashPayload) => void, hash: () => string) {
  const seen = new Set<string>()
  return (source: CrashSource, thrown: unknown): void => {
    if (isChunkLoadError(thrown) || seen.size >= MAX_PER_PAGE) return
    const p = crashPayload(source, thrown, hash())
    const key = `${p.name}\n${p.message}`
    if (seen.has(key)) return
    seen.add(key)
    send(p)
  }
}

// 不经 api 客户端：上报不要登录、不该触发 401 刷新与重试，边界崩的时候 runtime 也可能还没建好（同 stale.ts 直接 fetch）
function sendBeacon(p: CrashPayload): void {
  try {
    void fetch(resolveApiUrl('v1/client-errors', document.baseURI), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(p),
      // 同 runtime.tsx 的 sameOriginCookies：开发构建经 Amp 预览要带预览的 cookie，正式构建不带
      credentials: import.meta.env.DEV ? 'same-origin' : 'omit',
      // 页面马上要刷新或关掉时也尽量发出去
      keepalive: true,
    }).catch(() => undefined)
  } catch {
    // 地址拼不出来、fetch 不可用：不报了
  }
}

/** 三个错误边界的 componentDidCatch 与全局监听共用这一个 */
export const reportCrash = createCrashReporter(sendBeacon, () => window.location.hash)

/** 在两个入口的 main 里各调一次：接住边界之外的报错（事件回调、异步里抛的，以及没有边界兜着的渲染错误） */
export function installCrashReporter(): void {
  window.addEventListener('error', (event) => reportCrash('error', event.error ?? event.message))
  window.addEventListener('unhandledrejection', (event) => reportCrash('unhandledrejection', event.reason))
}
