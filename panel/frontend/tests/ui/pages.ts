import type { Browser, Locator, Page } from '@playwright/test'
import { MOCK_ACCOUNTS } from '../../dev/mock-api.ts'
import { ADVANCED_PANES, MODULES, SUBPAGES, type ModuleKey } from '../../src/admin/modules.ts'
import { PAGES, type PageKey } from '../../src/customer/pages.ts'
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

/** 后台页面：原 tests/browser/admin.spec.ts 的 S1 清单，加上优惠券（12-06 复测：淡显行的文字对比度只在这页出现）与链式组（12-07：手搭表头与数据列错开） */
const ADMIN_PATHS = [
  '/dash',
  '/users/list',
  '/billing/orders',
  '/marketing/coupons',
  '/plans',
  '/nodes/nodes',
  '/nodes/chain',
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

/**
 * 全站每一页（列表里的标签对齐用，比上面的清单全）：后台按模块登记表（modules.ts）展开每个页签、分段子页与「高级」面，
 * 用户端按页面登记表（pages.ts）走 375 与 1280 两个宽度。新页面登记了就自动在内，不用再往这里加
 */
export function everyPage(app: App): Visit[] {
  if (app === 'customer') {
    const paths = (Object.keys(PAGES) as PageKey[]).filter((k) => k !== 'me').map((k) => (k === 'checkout' ? `/checkout?plan=${MOCK_PLAN}` : `/${k}`))
    return [NARROW, WIDE].flatMap((width) => [...paths, ...(width === NARROW ? ['/me'] : [])].map((path) => ({ path, width })))
  }
  const paths = (Object.keys(MODULES) as ModuleKey[]).flatMap((m) => {
    const tabs = MODULES[m].tabs
    if (!tabs) return [`/${m}`]
    return tabs.flatMap(([t]) => {
      const subs = [...(SUBPAGES[`${m}:${t}`] ?? []), ...(ADVANCED_PANES[`${m}:${t}`] ?? [])].map(([s]) => `/${m}/${t}/${s}`)
      return subs.length ? subs : [`/${m}/${t}`]
    })
  })
  // 地址里带筛选才出来的列表：套餐页的「独立节点」页签
  return [...paths, '/plans?kind=nodes'].map((path) => ({ path, width: WIDE }))
}

/** 后台的详情页：列表地址 → 点哪个进第一条（详情地址里的 id 随假后端种子走，不写死） */
export const DETAIL_ENTRIES: Readonly<Record<string, string>> = {
  '/users/list': 'main tbody tr',
  '/billing/orders': 'main tbody tr',
  '/billing/nodes': 'main tbody tr',
  '/plans': 'main tbody tr',
  '/nodes/nodes': 'main [class*="_nameCell_"]',
  '/servers': 'main [class*="_snameBtn_"]',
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

// ----------------------------------------------------------------------------
//  订阅导入页（src/customer/import）：浏览器打开订阅链接时面板下发的单页，不在用户端的 hash 路由里、不用登录。
//  它和用户端共用令牌、kit 组件与 App 列表（clients.ts），但独立构建、平时点不到，改主站时最容易漏看。
//  所以截图对比与运行时检查都带上它，场景只在这里列一次：开发期由用户端的 vite 下发，?s= 选夹具（dev/import-page.ts）
// ----------------------------------------------------------------------------

export const IMPORT_SCENES = ['default', 'expired', 'unlimited', 'reseller'] as const
export const IMPORT_WIDTHS = [NARROW, WIDE] as const

/** 打开导入页的一个场景，等标题出来、字体载完、关掉动画 */
export async function openImport(page: Page, scene: (typeof IMPORT_SCENES)[number], width: number): Promise<void> {
  await openSingle(page, `/import/import.html?s=${scene}`, width)
}

/** 分销礼品卡的公共兑换页（src/customer/redeem）：同导入页，独立构建、不登录、平时点不到；只截首屏（输卡密），宽度同导入页 */
export async function openRedeem(page: Page, width: number): Promise<void> {
  await openSingle(page, '/redeem/redeem.html', width)
}

/** 被比的这份页面里有没有兑换页：截图对比的 base 早于兑换页时没有，base 那一遍跳过，head 上记成新页面 */
export async function hasRedeem(page: Page): Promise<boolean> {
  const r = await page.request.get('/redeem/redeem.html')
  return r.ok() && /<title>兑换(?:礼品卡|订阅)<\/title>/.test(await r.text())
}

async function openSingle(page: Page, url: string, width: number): Promise<void> {
  await page.setViewportSize({ width, height: height(width) })
  await page.goto(url)
  await page.getByRole('heading', { level: 1 }).waitFor()
  await page.addStyleTag({ content: CALM })
  await page.evaluate(() => document.fonts.ready.then(() => undefined))
}

// ----------------------------------------------------------------------------
//  打开状态：点一下才出现的东西（弹窗、抽屉、菜单、下拉、页内展开）。首屏截图看不到它们，共用组件改了（如 Modal 的内距）
//  就漏过去。每个状态 = 页面地址 + 几步点击（写法同 tests/browser：getByRole / getByText / getByLabel）+ 打开后应可见的那一块。
//  只点开、不确认：长按键、确认键一律不碰。假后端里点不出来的不列：
//  - 用户端结算页的「放到哪里」（LandingChooser）：种子用户只有一份在用的订阅，且它有待支付的续费单，落点只剩「新开一份」，直接跳过选择
//  - 「添加到 App」的「别的设备」：有二维码，码里是每次起服务都随机的令牌
// ----------------------------------------------------------------------------

type Step = (page: Page) => Promise<unknown>
type Role = Parameters<Page['getByRole']>[0]

interface OpenState {
  /** 截图名里的状态名：<端>-<状态>-<宽度>.png；与页面名（slug）不重 */
  name: string
  path: string
  widths: readonly number[]
  steps: readonly Step[]
  /** 打开后应可见的那一块；运行时检查只查它里面 */
  shows: (page: Page) => Locator
  /** 页内展开或换页（不是盖在上面的浮层）：截整页；浮层只截视口 */
  inline?: boolean
}

/** 点第一个符合的：字符串精确匹配，正则按正则 */
const press =
  (role: Role, name: string | RegExp): Step =>
  (p) =>
    p.getByRole(role, { name, exact: typeof name === 'string' }).first().click()
/** 用键盘打开：375 宽时角落的提醒浮在列表上，可能挡住鼠标点；键盘不受遮挡影响 */
const enter =
  (role: Role, name: string | RegExp): Step =>
  (p) =>
    p.getByRole(role, { name, exact: typeof name === 'string' }).first().press('Enter')
/** 把元素滚到视口顶上：手机宽时底部浮着提醒与导航，在下半屏打开的菜单会被它们盖住 */
const toTop =
  (role: Role, name: string | RegExp): Step =>
  (p) =>
    p.getByRole(role, { name, exact: typeof name === 'string' }).first().evaluate((e) => e.scrollIntoView({ block: 'start' }))
const dialog = (name: string | RegExp) => (p: Page) => p.getByRole('dialog', { name, exact: typeof name === 'string' })
const menu = (name: string | RegExp) => (p: Page) => p.getByRole('menu', { name, exact: typeof name === 'string' })
const listbox = (p: Page) => p.getByRole('listbox')

const BOTH = [NARROW, WIDE] as const
const RESELLER_ROW = /^「A20261130」的(更多)?操作$/

/** 用户端。375 宽的账户入口是「我的」页（/me），已在页面清单里，那里没有浮层 */
const CUSTOMER_STATES: OpenState[] = [
  { name: 'account-menu', path: '/subs', widths: [WIDE], steps: [press('button', /^张伟/)], shows: menu('账户') },
  { name: 'notices', path: '/subs', widths: BOTH, steps: [press('button', /^展开(全部|提醒)/)], shows: (p) => p.getByRole('region', { name: '全部提醒' }) },
  { name: 'notice-read', path: '/subs', widths: BOTH, steps: [press('button', /^展开(全部|提醒)/), press('button', /香港节点维护/)], shows: dialog(/香港节点维护/) },
  { name: 'subs-rotate', path: '/subs', widths: BOTH, steps: [press('button', /^换新链接/)], shows: dialog('换一个新链接？') },
  { name: 'subs-add', path: '/subs', widths: BOTH, steps: [press('button', '添加到 App')], shows: dialog('把这份添加到 App') },
  { name: 'subs-import', path: '/subs', widths: BOTH, steps: [press('button', '添加到 App'), press('radio', /^就是现在这台/)], shows: dialog('把这份添加到 App') },
  { name: 'wallet-redeem', path: '/wallet', widths: BOTH, steps: [press('button', '兑换卡')], shows: dialog('兑换卡') },
  { name: 'orders-cancel', path: '/orders', widths: BOTH, steps: [press('button', '取消订单')], shows: dialog('取消这笔订单？') },
  {
    name: 'orders-open',
    path: '/orders',
    widths: BOTH,
    steps: [press('button', /^专业版 · 月付续费 12-01/)],
    shows: (p) => p.getByRole('button', { name: /^专业版 · 月付续费 12-01/, expanded: true }).locator('..'),
    inline: true,
  },
  { name: 'account-device-off', path: '/account', widths: BOTH, steps: [press('button', /^Safari · iPhone/)], shows: dialog('让这台设备下线？') },
  { name: 'account-2fa', path: '/account', widths: BOTH, steps: [press('button', /^两步验证/)], shows: dialog('开启两步验证') },
  {
    name: 'tickets-new',
    path: '/tickets',
    widths: BOTH,
    steps: [press('link', /提交新工单/)],
    shows: (p) => p.locator('article', { has: p.getByRole('heading', { name: '提交新工单' }) }),
    inline: true,
  },
  { name: 'tickets-order-select', path: '/tickets', widths: BOTH, steps: [press('link', /提交新工单/), press('combobox', '关联订单（可选）')], shows: listbox },
  // 行尾「⋯」：卡片视图（宽屏缺省）叫「的更多操作」，紧凑视图（手机缺省）叫「的操作」
  // 设置页签是一组图标 + 标题 + 说明 + 右侧值的列表行（kit 的 Row），说明会折行
  { name: 'reseller-settings', path: '/reseller', widths: BOTH, steps: [press('tab', '设置')], shows: (p) => p.getByRole('tabpanel'), inline: true },
  { name: 'reseller-menu', path: '/reseller', widths: BOTH, steps: [toTop('button', RESELLER_ROW), enter('button', RESELLER_ROW)], shows: menu(RESELLER_ROW) },
  {
    name: 'reseller-destroy',
    path: '/reseller',
    widths: BOTH,
    steps: [toTop('button', RESELLER_ROW), enter('button', RESELLER_ROW), enter('menuitem', '销毁')],
    shows: dialog('销毁「A20261130」'),
  },
]

/** 后台（1280） */
const ADMIN_STATES: OpenState[] = [
  { name: 'account-menu', path: '/dash', widths: [WIDE], steps: [press('button', /账户菜单$/)], shows: menu('账户') },
  {
    name: 'palette',
    path: '/dash',
    widths: [WIDE],
    steps: [press('button', /^搜索或跳转/), (p) => p.getByRole('dialog', { name: '搜索与跳转' }).getByRole('combobox').fill('节点')],
    shows: dialog('搜索与跳转'),
  },
  { name: 'dash-drawer', path: '/dash', widths: [WIDE], steps: [press('button', '诊断摘要')], shows: dialog('诊断摘要') },
  { name: 'users-row-menu', path: '/users/list', widths: [WIDE], steps: [press('button', 'k.liu@example.net的操作')], shows: menu('k.liu@example.net的操作') },
  {
    name: 'users-disable',
    path: '/users/list',
    widths: [WIDE],
    steps: [press('button', 'k.liu@example.net的操作'), press('menuitem', '停用账号')],
    shows: dialog('停用 k.liu@example.net？'),
  },
  { name: 'users-status-select', path: '/users/list', widths: [WIDE], steps: [press('combobox', '账号状态')], shows: listbox },
  {
    name: 'user-reset-link',
    path: '/users/list',
    widths: [WIDE],
    steps: [press('cell', 'k.liu@example.net VIP'), press('button', /^更多操作/), press('menuitem', '重置订阅链接')],
    shows: dialog('更换订阅地址？'),
  },
  { name: 'nodes-row-menu', path: '/nodes/nodes', widths: [WIDE], steps: [press('button', '香港 01 · 原生 的操作')], shows: menu('香港 01 · 原生 的操作') },
  { name: 'chain-import', path: '/nodes/chain', widths: [WIDE], steps: [press('button', '导入外部落地')], shows: dialog(/^导入外部落地到「/) },
  { name: 'plans-new', path: '/plans', widths: [WIDE], steps: [press('button', '新建')], shows: dialog('新建') },
  { name: 'billing-order', path: '/billing/orders', widths: [WIDE], steps: [press('cell', '新购')], shows: (p) => p.getByRole('main'), inline: true },
  {
    name: 'system-fold',
    path: '/system/site',
    widths: [WIDE],
    steps: [(p) => p.getByText('搜索收录', { exact: true }).click()],
    shows: (p) => p.locator('details[open]', { hasText: '搜索收录' }),
    inline: true,
  },
]

export const openStates = (app: App): readonly OpenState[] => (app === 'admin' ? ADMIN_STATES : CUSTOMER_STATES)

/**
 * 打开一个状态：先回到干净的页面（换地址并重新载入，上一个状态的浮层、展开、滚动都清掉），点完等那一块可见、
 * 鼠标挪开（免得截到悬停样式）、页面与网络再稳下来。打不开就抛错，调用方记一笔
 */
export async function openState(page: Page, s: OpenState, width: number): Promise<Locator> {
  await page.evaluate((path) => {
    location.hash = path
  }, s.path)
  // 重新载入在机器忙、vite 刚补完依赖优化时可能很慢：先等导航提交，再给足时间等 load
  await page.reload({ waitUntil: 'commit' })
  await page.waitForLoadState('load', { timeout: 120_000 })
  await page.addStyleTag({ content: CALM })
  if (!(await visit(page, { path: s.path, width }))) throw new Error(`${s.path} 15 秒内没就绪`)
  for (const step of s.steps) await step(page)
  const target = s.shows(page)
  await target.waitFor({ state: 'visible', timeout: 15_000 })
  await page.mouse.move(0, 0)
  await page.evaluate(() => {
    const w = window as unknown as Record<string, unknown>
    w.__uiLast = null
    w.__uiStart = performance.now()
    w.__uiPrev = null
  })
  if (!(await settle(page, Date.now() + 15_000))) throw new Error('打开后 15 秒内没稳下来')
  return target
}

/** 浮层自己滚动时把它滚到底，返回是否滚了（有就再截一张 -end） */
export function scrollOverlayToEnd(target: Locator): Promise<boolean> {
  return target.evaluate((root) => {
    let moved = false
    for (const e of [root, ...root.querySelectorAll('*')]) {
      const oy = getComputedStyle(e).overflowY
      if ((oy === 'auto' || oy === 'scroll') && e.scrollHeight > e.clientHeight + 1) {
        e.scrollTop = e.scrollHeight
        moved = true
      }
    }
    return moved
  })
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
  try {
    return await settle(page, Date.now() + 15_000)
  } finally {
    await page.evaluate(() => {
      const w = window as unknown as Record<string, unknown>
      w.__uiSeen = document.body.innerText
    })
  }
}

/**
 * 等页面与网络都稳下来，过了 deadline 返回 false。页面上看着稳了还不够：vite 开发服务首次按需编译懒加载的页面要一会儿，
 * 那段时间正文可能一直停在外框上。所以还要网络静下来（没有在途请求、400ms 内没有新动静）；不满足就重新等页面稳
 */
async function settle(page: Page, deadline: number): Promise<boolean> {
  try {
    for (;;) {
      await waitCalm(page, deadline - Date.now())
      const n = net.get(page)!
      if (n.inflight === 0 && Date.now() - n.at >= 400) return true
      if (Date.now() > deadline) return false
      await page.waitForTimeout(100)
      await page.evaluate(() => {
        ;(window as unknown as Record<string, unknown>).__uiLast = null
      })
    }
  } catch {
    return false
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
 * 工单号（TK<日期>-<随机>）。按 UUID 截出来的短号（「订阅 5fd2bce8」、账号页的用户 ID）不在这里擦：种子 id 在假后端里
 * 按名字固定（dev/mock/ids.ts 的 seedId），截出来的短号每次都一样、照样参与比对；新页面显示了随机 id 的短号会每次都红，去源头固定。
 * 只改文字节点，不动元素，版面照旧。页面开始时装一个 MutationObserver，React 重渲染改回去时在下一帧前再换掉
 */
function scrubRandom(): void {
  const fix = (n: Text) => {
    let s = n.data
      .replace(/(····)[A-Za-z0-9_-]{4}/g, '$1xxxx')
      .replace(/\bTK(\d{8})-[0-9A-F]{8}\b/g, 'TK$1-XXXXXXXX')
    // JSX 写成「····{尾号}」时尾号是紧跟着的另一个文字节点
    const prev = n.previousSibling
    if (prev?.nodeType === Node.TEXT_NODE && (prev as Text).data.endsWith('····')) s = s.replace(/^[A-Za-z0-9_-]{4}/, 'xxxx')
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
