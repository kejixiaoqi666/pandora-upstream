// ---------------------------------------------------------------------------
// 发版后旧标签页自己换新：
// ① 懒加载的分包被新哈希替换而取不到（vite:preloadError、动态 import 失败）→ 自动整页刷新一次，不让用户点「刷新」；
// ② 标签页开着不动时，定期核对入口页引用的脚本哈希，发现已发新版本就记下，等用户下一次换页（hash 变化）再刷新，
//    这样不会在用户填表中途突然刷新，也赶在旧分包被删、接口形状变了之前换掉。
// 防循环：自动刷新在同一标签页内 30 秒内最多一次（sessionStorage 记时间，不含任何秘密）；
// 刷了还取不到就交给各边界显示「刷新页面」按钮。
// ---------------------------------------------------------------------------

const RELOAD_KEY = 'pandora-stale-reload'
export const RELOAD_GAP_MS = 30_000
export const CHECK_INTERVAL_MS = 10 * 60_000

function session(): Storage | null {
  try {
    return window.sessionStorage
  } catch {
    return null
  }
}

/** 这次能不能自动刷新：30 秒内刷过就不再刷；存储不可用时不自动刷（免得刷出死循环） */
export function mayAutoReload(now: number, last: string | null): boolean {
  if (last === null) return true
  const t = Number(last)
  return !Number.isFinite(t) || now - t >= RELOAD_GAP_MS || now < t
}

/** 发起一次自动刷新。返回 true 表示已发起（调用方显示「正在更新」），false 表示不能再自动刷（显示手动按钮） */
export function reloadForNewVersion(): boolean {
  const store = session()
  if (!store) return false
  const now = Date.now()
  if (!mayAutoReload(now, store.getItem(RELOAD_KEY))) return false
  store.setItem(RELOAD_KEY, String(now))
  window.location.reload()
  return true
}

/** 入口页里模块脚本的地址，按出现顺序 */
export function entryScripts(html: string): string[] {
  const out: string[] = []
  for (const m of html.matchAll(/<script\b[^>]*>/gi)) {
    const tag = m[0]
    if (!/\btype\s*=\s*["']module["']/i.test(tag)) continue
    const href = /\bsrc\s*=\s*["']([^"']+)["']/i.exec(tag)?.[1]
    if (href) out.push(href)
  }
  return out
}

/** 线上入口引用的脚本与本页启动时的不一样，就是发了新版本；线上取不到脚本（拿到的不是入口页）不算 */
export function isStale(current: readonly string[], latest: readonly string[]): boolean {
  return latest.length > 0 && current.join('\n') !== latest.join('\n')
}

function currentEntryScripts(): string[] {
  return [...document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]')].map((s) => s.getAttribute('src') ?? '')
}

/** 在两个入口的 main 里各调一次 */
export function installStaleGuard(): void {
  const started = currentEntryScripts()
  let stale = false
  let checking = false
  let lastCheck = Date.now()

  window.addEventListener('vite:preloadError', (event) => {
    if (reloadForNewVersion()) event.preventDefault()
  })

  const check = async () => {
    if (stale || checking || document.visibilityState !== 'visible') return
    checking = true
    lastCheck = Date.now()
    try {
      const res = await fetch(window.location.pathname, { cache: 'no-store', credentials: 'omit' })
      if (!res.ok) return
      stale = isStale(started, entryScripts(await res.text()))
    } catch {
      // 断网、被拦截：下次再查，不打扰用户
    } finally {
      checking = false
    }
  }

  // 下一次换页时顺带换新：地址 hash 变了才刷新，hash 保留，用户落在他要去的页面
  window.addEventListener('hashchange', () => {
    if (stale) reloadForNewVersion()
  })
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible' && Date.now() - lastCheck >= CHECK_INTERVAL_MS / 2) void check()
  })
  window.setInterval(() => void check(), CHECK_INTERVAL_MS)
}
