import type { Browser, Page } from '@playwright/test'
import { MOCK_ACCOUNTS } from '../../dev/mock-api.ts'
import { baseURL, type App } from './env.ts'

// ============================================================================
//  界面守卫的公共件：两个应用各查哪些页面、在什么宽度，怎么免点登录、怎么等页面就绪。
//  登录与就绪的口径照 .agents/skills/run-pandora/scripts/ui-shots.sh：页面里直接调登录接口拿 refresh cookie，
//  写上会话提示再刷新；就绪 = 没有 aria-busy、正文有字、和上一页不同，且正文与页高 400ms 内没再变。
// ============================================================================

export interface Visit {
  path: string
  width: number
}

export const WIDE = 1280
export const NARROW = 375
const height = (width: number) => (width === NARROW ? 812 : 900)

/** 假后端种子里的标准版（dev/mock/customer/catalog.ts 的第一个套餐），确认页要带 ?plan= 才有内容 */
const MOCK_PLAN = '6f1c2a10-0000-4000-8000-000000000001'

/** 用户端页面；/me 只在手机宽度存在（桌面会被改写成 /subs） */
const CUSTOMER_PATHS = ['/subs', '/plans', `/checkout?plan=${MOCK_PLAN}`, '/orders', '/wallet', '/referral', '/messages', '/tickets', '/help', '/account']
const PHONE_ONLY = ['/me']

/** 后台页面：与原 tests/browser/admin.spec.ts 的 S1 同一张清单 */
const ADMIN_PATHS = [
  '/dash',
  '/users/list',
  '/billing/orders',
  '/plans',
  '/nodes/nodes',
  '/servers',
  '/subscription',
  '/payment/providers',
  '/system/site',
  '/security/todo',
  '/security/todo/behavior',
  '/security/todo/cases',
  '/security/protect/sub',
  '/security/protect/site',
  '/security/protect/node',
  '/tickets',
]

/** 运行时检查：每页查一次，用户端桌面宽（/me 用手机宽），后台 1280 */
export function runtimeVisits(app: App): Visit[] {
  if (app === 'admin') return ADMIN_PATHS.map((path) => ({ path, width: WIDE }))
  return [...CUSTOMER_PATHS.map((path) => ({ path, width: WIDE })), ...PHONE_ONLY.map((path) => ({ path, width: NARROW }))]
}

/** 截图对比：用户端 375 与 1280 各一遍，后台 1280；同一宽度的页面挨着截，宽度只切一次 */
export function screenshotVisits(app: App): Visit[] {
  if (app === 'admin') return ADMIN_PATHS.map((path) => ({ path, width: WIDE }))
  return [
    ...[...CUSTOMER_PATHS, ...PHONE_ONLY].map((path) => ({
      path,
      width: NARROW,
    })),
    ...CUSTOMER_PATHS.map((path) => ({ path, width: WIDE })),
  ]
}

/** 截图文件名里用的页面名：/security/todo/cases → security_todo_cases */
export const slug = (path: string) =>
  path
    .replace(/^\//, '')
    .replace(/[^a-zA-Z0-9-]+/g, '_')
    .replace(/_$/, '') || 'home'

/** 关动画、过渡与光标闪烁（假后端的 dev 服务没有 CSP，可以注入样式） */
const CALM = '*,*::before,*::after{transition:none!important;animation:none!important;caret-color:transparent!important;scroll-behavior:auto!important}'

/** 开一个已登录、浅色、关了动画的页面，停在第一个地址上 */
export async function openApp(browser: Browser, app: App, first: Visit): Promise<Page> {
  const context = await browser.newContext({
    baseURL: baseURL(app),
    viewport: { width: first.width, height: height(first.width) },
    locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai',
    colorScheme: 'light',
    reducedMotion: 'reduce',
  })
  await context.addInitScript(scrubRandom)
  const page = await context.newPage()
  watchNetwork(page)
  await page.goto('/#/login')
  const { email, password } = MOCK_ACCOUNTS[app]
  const status = await page.evaluate(
    async ({ app, email, password }) => {
      const r = await fetch('v1/auth/login', {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, password }),
      })
      if (r.ok) {
        localStorage.setItem(`pandora-${app}-session`, '1')
        localStorage.setItem('pandora-theme', 'light')
      }
      return r.status
    },
    { app, email, password },
  )
  if (status !== 200) throw new Error(`假后端登录失败（HTTP ${status}）：${baseURL(app)}`)
  await page.goto(`/#${first.path}`)
  await page.reload()
  await page.addStyleTag({ content: CALM })
  return page
}

/** 每个页面在途的请求数与最近一次网络动静（node 这一侧的毫秒）；实时事件流是长连接，不算 */
const net = new WeakMap<Page, { inflight: number; at: number }>()
function watchNetwork(page: Page): void {
  const state = { inflight: 0, at: Date.now() }
  net.set(page, state)
  const longLived = (url: string) => /\/v1\/events(\?|$)/.test(url)
  page.on('request', (r) => {
    if (longLived(r.url())) return
    state.inflight++
    state.at = Date.now()
  })
  const done = (r: { url(): string }) => {
    if (longLived(r.url())) return
    state.inflight = Math.max(0, state.inflight - 1)
    state.at = Date.now()
  }
  page.on('requestfinished', done)
  page.on('requestfailed', done)
}

/**
 * 前往一个地址并等它就绪：宽度变了才改视口；地址之间只改 location.hash（应用不重载，注入的样式还在）。
 * 15 秒没就绪返回 false，调用方决定照截还是记一笔
 */
export async function visit(page: Page, v: Visit): Promise<boolean> {
  const size = page.viewportSize()
  if (size?.width !== v.width) await page.setViewportSize({ width: v.width, height: height(v.width) })
  await page.evaluate((path) => {
    const w = window as unknown as Record<string, unknown>
    w.__uiLast = null
    w.__uiStart = performance.now()
    w.__uiPrev = w.__uiSeen ?? null
    if (location.hash !== `#${path}`) location.hash = `#${path}`
    window.scrollTo(0, 0)
  }, v.path)
  const deadline = Date.now() + 15_000
  try {
    // 页面上看着稳了还不够：vite 开发服务首次按需编译懒加载的页面要一会儿，那段时间正文可能一直停在外框上。
    // 所以还要网络静下来（没有在途请求、400ms 内没有新动静）；不满足就重新等页面稳
    for (;;) {
      await waitCalm(page, deadline - Date.now())
      const n = net.get(page)!
      if (n.inflight === 0 && Date.now() - n.at >= 400) break
      if (Date.now() > deadline) throw new Error('timeout')
      await page.waitForTimeout(100)
      await page.evaluate(() => {
        ;(window as unknown as Record<string, unknown>).__uiLast = null
      })
    }
    return true
  } catch {
    return false
  } finally {
    await page.evaluate(() => {
      const w = window as unknown as Record<string, unknown>
      w.__uiSeen = document.body.innerText
    })
  }
}

/** 页面里稳了：没有 aria-busy、正文有字且和上一页不同，正文与页高 400ms 内没再变 */
function waitCalm(page: Page, timeout: number) {
  return page.waitForFunction(
    () => {
      const w = window as unknown as Record<string, unknown>
      const now = performance.now()
      const body = document.body.innerText
      const sig = `${body}|${document.documentElement.scrollHeight}`
      // 正文要和上一页不同；两页本来就一样（/security/todo 直接显示行为判定子页、地址不改写）时 1.5 秒后放过
      const moved = body !== w.__uiPrev || now - (w.__uiStart as number) > 1500
      const ok = !document.querySelector('[aria-busy=true]') && body.trim().length > 40 && moved
      if (!ok || w.__uiLast !== sig) {
        w.__uiLast = sig
        w.__uiAt = now
        return false
      }
      return now - (w.__uiAt as number) >= 400
    },
    undefined,
    { timeout: Math.max(timeout, 1), polling: 100 },
  )
}

/**
 * 假后端每次启动都随机生成的字样换成定值，免得 base 与 head 两次起服务就截出不同：订阅链接尾号（「····a3f9」，令牌随机）、
 * 用户 ID（title 是完整的 UUID）、后台按 UUID 前 8 位显示的短号（「订阅 5fd2bce8」）、工单号（TK<日期>-<随机>）。
 * 只改文字节点，不动元素，版面照旧。页面开始时装一个 MutationObserver，React 重渲染改回去时在下一帧前再换掉
 */
function scrubRandom(): void {
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
  const fix = (n: Text) => {
    let s = n.data
      .replace(/(····)[A-Za-z0-9_-]{4}/g, '$1xxxx')
      .replace(/\bTK(\d{8})-[0-9A-F]{8}\b/g, 'TK$1-XXXXXXXX')
      .replace(/\b(?=[0-9a-f]*\d)(?=[0-9a-f]*[a-f])[0-9a-f]{8}\b/g, 'xxxxxxxx')
    // JSX 写成「····{尾号}」时尾号是紧跟着的另一个文字节点
    const prev = n.previousSibling
    if (prev?.nodeType === Node.TEXT_NODE && (prev as Text).data.endsWith('····')) s = s.replace(/^[A-Za-z0-9_-]{4}/, 'xxxx')
    const owner = n.parentElement
    if (owner && owner.childNodes.length === 1 && uuid.test(owner.getAttribute('title') ?? '')) s = 'xxxxxxxx'
    if (s !== n.data) n.data = s
  }
  const sweep = () => {
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
    for (let n = walker.nextNode(); n; n = walker.nextNode()) fix(n as Text)
  }
  const start = () => {
    sweep()
    // 自己改文字也会触发观察者；改完的值再跑一遍不会再变，不会循环
    new MutationObserver(sweep).observe(document.body, {
      subtree: true,
      childList: true,
      characterData: true,
    })
  }
  if (document.body) start()
  else document.addEventListener('DOMContentLoaded', start)
}
