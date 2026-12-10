import { resolveApiUrl } from '../core/api'
import { isChunkLoadError } from './chunk-error'
import type { CrashSource } from './crash-report'

// 前端报错上报的整理与发送（说明见 crash-report.ts）。按需加载：没出错的页面不下载这段，不占首屏体积。

/** 与 Go clientlog/handler 的 clientErrorRequest 一致；notice 是用户碰壁（见 crash-report.ts 的 reportNotice） */
export interface CrashPayload {
  source: CrashSource | 'notice'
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

const MAX_NOTICES_PER_PAGE = 10

/**
 * 用户碰壁的上报函数：同一个标签页里同一个提示只报一次（刷新、来回点不重复计数，每小时分组看的是有几回有人碰到），
 * 存储不可用时退回只在本页内去重；store 由调用方给（测试里换成假的）
 */
export function createNoticeReporter(send: (p: CrashPayload) => void, hash: () => string, store: Pick<Storage, 'getItem' | 'setItem'> | null) {
  const seen = new Set<string>()
  return (kind: string): void => {
    const key = `pandora-notice:${kind}`
    if (seen.has(key) || seen.size >= MAX_NOTICES_PER_PAGE) return
    seen.add(key)
    try {
      if (store?.getItem(key)) return
      store?.setItem(key, '1')
    } catch {
      // 存储不可用（隐私模式、被禁用）：只靠本页的去重
    }
    send({ source: 'notice', name: kind, message: '', stack: '', page: pageRoute(hash()) })
  }
}

function sessionStore(): Storage | null {
  try {
    return window.sessionStorage
  } catch {
    return null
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

/** 去重与每页上限对整个页面生效：分包只加载一次，这一个实例一直用 */
export const reportCrash = createCrashReporter(sendBeacon, () => window.location.hash)

export const reportNotice = createNoticeReporter(sendBeacon, () => window.location.hash, sessionStore())
