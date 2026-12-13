import { chromium, expect, test as base, type Browser, type Page } from '@playwright/test'
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { FONT_WEIGHTS, SPACE_LADDER, allowedFontPx } from '../../src/styles/design-tokens.ts'
import { MOCK_ACCOUNTS } from '../../dev/mock-api.ts'
import { APPS, baseURL, type App } from './env.ts'
import { DETAIL_ENTRIES, IMPORT_SCENES, IMPORT_WIDTHS, NARROW, everyPage, openApp, openImport, openRedeem, openState, openStates, runtimeVisits, visit } from './pages.ts'

// ============================================================================
//  运行时检查（两端）：读浏览器算出的样式，规则见 .agents/rules/design-spec.md，清单只从 src/styles/design-tokens.ts 取。
//  源码守卫（tests/tokens.test.ts）只看写下来的值，拦不住组件默认值、calc 与令牌叠出来的值、元素自带的浏览器默认边距；
//  这里看的是结果：
//  - spacing：padding / margin / gap 在 SPACE_LADDER 上。放行的只有几何尺寸：搜索框给放大镜留的 30、单位后缀按字数
//    算出的右内距、仪表盘横轴与纵轴刻度对齐、读屏专用元素的 -1px、用 1px gap 画的发丝分隔线（图表柱段），
//    以及 auto 外边距算出来的剩余空间（> 32 或非整数的 margin）
//  - font-size：在这一端的 allowedFontPx 上；font-weight：在 FONT_WEIGHTS 上。只看直接含非空白文字的元素
//  - control-height：搜索框同一行的下拉与按钮和搜索框同高（分段、页签这类切换控件不算）
//  - selected-state：筛选胶囊（FilterTabs）选中项对背后底色 ≥ SELECTED_MIN:1，组本身没有外框
//  - text-contrast：文字（叠上祖先 opacity）对背后底色 ≥ 4.5:1；禁用的控件、aria-hidden 的装饰与品牌标记、透明的不查
//  - column-align：手搭的表头（grid / flex 的一行短词）每一格与下面各数据行同序号那一格左缘、右缘或中线对齐（<table> 不查）
//  不看 svg 里的元素、零尺寸元素与 display: contents。
//  除了每页，还查 pages.ts 的打开状态（弹窗、菜单、下拉、展开）里打开的那一块，记在 pending.json 的 open:<状态名> 下。
//  已知还没收完的写在 pending.json（端 → 规则 → 页面或打开状态 → 违例签名），只许变短：多出来的是新违例，判红；
//  记着的已经不再出现也判红，提示把它删掉。UI_UPDATE_PENDING=1 时按这次的结果重写 pending.json，不判。
//  签名 = `<标签>.<首个类名> <属性>=<值>`，CSS Modules 的类名去掉 vite 加的哈希，只留源码里的名字，免得每次改样式都变；
//  元素自己没有类名时前面带上最近一个有类名的祖先（`button.tab span fontWeight=500`）
// ============================================================================

const test = base.extend<{ closeContexts: void; scrollbars: Browser }>({
  // 每条用例在共用浏览器里开的上下文（openApp 每次新开一个、登录、停在应用里），用例结束时由夹具关掉，失败、超时也关。
  // 这个文件的用例在同一个 worker 里依次跑，不关的话前面每一条的应用都还开着（轮询、实时事件流照跑），越往后内存越紧：
  // 3.8G、没有 swap 的 orb 上跑到佣金页、工单页那几条时导航 30 秒超时或进程被 OOM 杀掉（12-07）
  closeContexts: [
    async ({ browser }, use) => {
      await use()
      await Promise.all(browser.contexts().map((c) => c.close()))
    },
    { auto: true },
  ],
  // 无头 Chromium 缺省藏滚动条，量不出「有滚动条的页往左偏」；要量的用例用这个显示滚动条的浏览器，用完（含失败）由夹具关掉
  // eslint-disable-next-line no-empty-pattern
  scrollbars: async ({}, use) => {
    const browser = await chromium.launch({ ignoreDefaultArgs: ['--hide-scrollbars'] })
    await use(browser)
    await browser.close()
  },
})

const RULE_DOC = '.agents/rules/design-spec.md'
const PENDING_FILE = join(dirname(fileURLToPath(import.meta.url)), 'pending.json')
const RULES = ['spacing', 'font-size', 'font-weight', 'control-height', 'selected-state', 'text-contrast', 'column-align'] as const
type Rule = (typeof RULES)[number]
/** 端 → 规则 → 页面 → 排好序的签名 */
type Pending = Record<App, Record<Rule, Record<string, string[]>>>

const emptyApp = (): Record<Rule, Record<string, string[]>> => ({
  spacing: {},
  'font-size': {},
  'font-weight': {},
  'control-height': {},
  'selected-state': {},
  'text-contrast': {},
  'column-align': {},
})

function readPending(): Pending {
  const raw = existsSync(PENDING_FILE) ? (JSON.parse(readFileSync(PENDING_FILE, 'utf8')) as Partial<Pending>) : {}
  return {
    customer: { ...emptyApp(), ...raw.customer },
    admin: { ...emptyApp(), ...raw.admin },
  }
}

/** 在页面里收集一页的违例签名（函数体在浏览器里跑，只能用传进去的参数）；scoped 时只查打开状态标上 data-ui-scope 的那一块 */
function collect(page: Page, app: App, scoped = false) {
  return page.evaluate(
    ({ app, scoped, ladder, fontPx, weights, selectedMin }) => {
      const scale = new Set(ladder)
      const sizes = new Set(fontPx)
      const weightSet = new Set(weights)
      const props = ['paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft', 'marginTop', 'marginRight', 'marginBottom', 'marginLeft', 'rowGap', 'columnGap'] as const
      const geometric = (e: Element, p: string, n: number) =>
        (e.matches('input') && p === 'paddingLeft' && n === 30) ||
        (e.matches('input') && p === 'paddingRight' && e.parentElement?.querySelector('[id$="-unit"]') != null) ||
        (/(^|\s)_axis_/.test(e.className.toString()) && p === 'paddingLeft') ||
        (/srOnly/.test(e.className.toString()) && p.startsWith('margin')) ||
        ((p === 'rowGap' || p === 'columnGap') && n === 1)
      // vite 开发期的 CSS Modules 类名是 `_<源码类名>_<哈希>`（同名再加 `_<序号>`），只留源码类名
      const local = (c: string) => c.replace(/^_(.+?)_[a-z0-9]{5,}(?:_\d+)?$/i, '$1')
      const named = (e: Element) => {
        const first = e.className.toString().trim().split(/\s+/)[0]
        return first ? `${e.tagName.toLowerCase()}.${local(first)}` : null
      }
      // 没有类名的元素（组件里裸的 <span>）带上最近一个有类名的祖先，免得只剩一个「span」认不出是谁
      const sig = (e: Element) => {
        const own = named(e)
        if (own) return own
        for (let a = e.parentElement; a; a = a.parentElement) {
          const up = named(a)
          if (up) return `${up} ${e.tagName.toLowerCase()}`
        }
        return e.tagName.toLowerCase()
      }
      const ownText = (e: Element) => [...e.childNodes].some((n) => n.nodeType === Node.TEXT_NODE && n.textContent!.trim() !== '')
      const found = {
        spacing: new Set<string>(),
        'font-size': new Set<string>(),
        'font-weight': new Set<string>(),
        'control-height': new Set<string>(),
        'selected-state': new Set<string>(),
        'text-contrast': new Set<string>(),
        'column-align': new Set<string>(),
      }
      // 后台沿用原 S1 的范围（主区与侧栏）；用户端整个应用根；打开状态只查打开的那一块（弹窗挂在 body 下，不在上面两处）
      const roots = scoped
        ? [...document.querySelectorAll('[data-ui-scope]')]
        : app === 'admin'
          ? [document.getElementById('admin-panel'), document.querySelector('aside, nav')]
          : [document.getElementById('root')]
      for (const root of roots) {
        if (!root) continue
        for (const e of [root, ...root.querySelectorAll('*')]) {
          if (e.closest('svg')) continue
          const box = e.getBoundingClientRect()
          if (box.width === 0 && box.height === 0) continue
          const cs = getComputedStyle(e)
          if (cs.display === 'contents') continue
          for (const p of props) {
            const n = Math.abs(parseFloat(cs[p]))
            if (!Number.isFinite(n) || scale.has(n)) continue
            if (p.startsWith('margin') && (n > 32 || n % 1 !== 0)) continue
            if (geometric(e, p, n)) continue
            found.spacing.add(`${sig(e)} ${p}=${n}`)
          }
          if (!ownText(e)) continue
          const size = parseFloat(cs.fontSize)
          if (!sizes.has(size)) found['font-size'].add(`${sig(e)} fontSize=${size}`)
          const weight = parseFloat(cs.fontWeight)
          if (!weightSet.has(weight)) found['font-weight'].add(`${sig(e)} fontWeight=${weight}`)
        }
      }
      // 搜索框所在那一行（往上找到第一个还装着别的控件的祖先）：下拉、按钮和搜索框同高（design-spec 第 6 节）
      for (const root of roots) {
        for (const input of root?.querySelectorAll('input[type="search"]') ?? []) {
          const ib = input.getBoundingClientRect()
          if (!ib.height) continue
          for (let a = input.parentElement; a && a !== root; a = a.parentElement) {
            const row = [...a.querySelectorAll('button, select, [role="combobox"]')].filter((c) => {
              const b = c.getBoundingClientRect()
              return c !== input && b.height > 0 && b.top < ib.bottom && b.bottom > ib.top && !c.closest('[role="radiogroup"], [role="tablist"]')
            })
            if (row.length === 0) {
              if (a.getBoundingClientRect().height > ib.height * 3) break
              continue
            }
            for (const c of row) {
              const h = c.getBoundingClientRect().height
              if (Math.abs(h - ib.height) > 0.5) found['control-height'].add(`${sig(c)} height=${Math.round(h)} search=${Math.round(ib.height)}`)
            }
            break
          }
        }
      }
      // 筛选胶囊（ui/FilterTabs，类名 tabs 的 radiogroup）：选中项叠出来的底色对它背后的底 ≥ SELECTED_MIN:1，
      // 组本身没有外框（比带框的 Segmented 弱一级）。颜色按 rgba / color(srgb …) 逐层往下叠
      const rgba = (c: string): number[] => {
        const m = (c.match(/[\d.]+/g) ?? ['0', '0', '0', '0']).map(Number)
        return c.startsWith('color(') ? [m[0]! * 255, m[1]! * 255, m[2]! * 255, m[3] ?? 1] : [m[0]!, m[1]!, m[2]!, m[3] ?? 1]
      }
      const backdrop = (e: Element | null): number[] => {
        const layers: number[][] = []
        for (let a = e; a; a = a.parentElement) {
          const c = rgba(getComputedStyle(a).backgroundColor)
          if (c[3]! > 0) layers.push(c)
          if (c[3] === 1) break
        }
        return layers.reverse().reduce((under, top) => [0, 1, 2].map((i) => top[i]! * top[3]! + under[i]! * (1 - top[3]!)), [255, 255, 255])
      }
      const luminance = (c: number[]) => {
        const f = (v: number) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4)
        return 0.2126 * f(c[0]!) + 0.7152 * f(c[1]!) + 0.0722 * f(c[2]!)
      }
      const ratio = (a: number[], b: number[]) => {
        const [lo, hi] = [luminance(a), luminance(b)].sort((x, y) => x - y)
        return (hi! + 0.05) / (lo! + 0.05)
      }
      for (const root of roots) {
        for (const group of root?.querySelectorAll('[role="radiogroup"]') ?? []) {
          if (local(group.className.toString().split(/\s+/)[0] ?? '') !== 'tabs') continue
          const gs = getComputedStyle(group)
          if (gs.boxShadow !== 'none' || parseFloat(gs.borderTopWidth) > 0) found['selected-state'].add(`${sig(group)} 有外框`)
          const on = group.querySelector('[role="radio"][aria-checked="true"]')
          if (!on) continue
          const r = ratio(backdrop(on), backdrop(group.parentElement))
          if (r < selectedMin) found['selected-state'].add(`${sig(on)} 选中对背后=${r.toFixed(2)}`)
        }
      }
      // 文字对比度：直接含文字的元素，文字色叠上自己与祖先的 opacity，对背后的底 ≥ 4.5:1（WCAG AA）。
      // 不查的（WCAG 1.4.3 本来就不要求）：禁用的控件（disabled、aria-disabled）；aria-hidden 的装饰与品牌标记
      // （付款方式里支付宝、微信的品牌色字标）；opacity 为 0 的（悬停才出现的柱顶数字，没出现时看不见）
      for (const root of roots) {
        for (const e of root ? [root, ...root.querySelectorAll('*')] : []) {
          if (e.closest('svg, [disabled], [aria-disabled="true"], [aria-hidden="true"]') || !ownText(e)) continue
          const box = e.getBoundingClientRect()
          if (box.width === 0 || box.height === 0) continue
          let opacity = 1
          for (let a: Element | null = e; a; a = a.parentElement) opacity *= parseFloat(getComputedStyle(a).opacity)
          if (opacity === 0) continue
          const fg = rgba(getComputedStyle(e).color)
          const bg = backdrop(e)
          const alpha = fg[3]! * opacity
          const text = [0, 1, 2].map((i) => fg[i]! * alpha + bg[i]! * (1 - alpha))
          const r = ratio(text, bg)
          if (r < 4.5) found['text-contrast'].add(`${sig(e)} contrast=${r.toFixed(2)}`)
        }
      }
      // 表头与数据列对齐：手搭的「表头 + 数据行」（各行各自一个 grid / flex），表头第 i 格与下面每行第 i 格左缘、右缘或中线对上（±1px）。
      // 表头 = 至少 3 格、自己和里面都没有可操作的东西、每格是不超过 8 个字的短词（至少 2 格有字）；数据行 = 后面布局相同
      // （display 一样、子元素个数一样）的兄弟，不到 2 行时取紧跟着的那个容器里的子元素；至少 2 行、至少一行不像表头
      // （有控件或长文字），免得卡片头、成组的按钮被当成表头。<table> 由浏览器对齐，不查。
      // 12-07：链式组成员表的末列 auto 在表头里是空的、在行里是操作，表头「倍率 / 链路 / 启用」整体错开一列
      const interactive = 'button, a[href], input, select, textarea, [role="switch"], [role="checkbox"], [role="button"], [tabindex]'
      const kids = (e: Element) => [...e.children].filter((c) => getComputedStyle(c).display !== 'none')
      const words = (e: Element) => (e.textContent ?? '').replace(/\s+/g, '')
      const headerLike = (e: Element) => {
        const cells = kids(e)
        return cells.length >= 3 && !e.matches(interactive) && !e.querySelector(interactive) && cells.every((c) => words(c).length <= 8) && cells.filter((c) => words(c) !== '').length >= 2
      }
      for (const root of roots) {
        for (const head of root?.querySelectorAll('*') ?? []) {
          if (head.closest('table, svg') || !/^(grid|flex|inline-grid|inline-flex)$/.test(getComputedStyle(head).display) || !headerLike(head)) continue
          const n = kids(head).length
          const display = getComputedStyle(head).display
          const sameShape = (r: Element) => kids(r).length === n && getComputedStyle(r).display === display
          let rows = [...(head.parentElement?.children ?? [])].slice([...head.parentElement!.children].indexOf(head) + 1).filter(sameShape)
          if (rows.length < 2 && head.nextElementSibling) rows = kids(head.nextElementSibling).filter(sameShape)
          if (rows.length < 2 || rows.every(headerLike)) continue
          kids(head).forEach((cell, i) => {
            const label = words(cell)
            if (!label) return
            const hb = cell.getBoundingClientRect()
            for (const r of rows) {
              const rb = kids(r)[i]!.getBoundingClientRect()
              if (rb.width === 0) continue
              const dx = Math.round(rb.left - hb.left)
              const dc = (rb.left + rb.right - hb.left - hb.right) / 2
              if (Math.abs(dx) > 1 && Math.abs(rb.right - hb.right) > 1 && Math.abs(dc) > 1) {
                found['column-align'].add(`${sig(head)} 「${label}」与数据列错开 ${dx}px`)
                break
              }
            }
          })
        }
      }
      return {
        spacing: [...found.spacing].sort(),
        'font-size': [...found['font-size']].sort(),
        'font-weight': [...found['font-weight']].sort(),
        'control-height': [...found['control-height']].sort(),
        'selected-state': [...found['selected-state']].sort(),
        'text-contrast': [...found['text-contrast']].sort(),
        'column-align': [...found['column-align']].sort(),
      }
    },
    {
      app,
      scoped,
      ladder: [...SPACE_LADDER],
      fontPx: allowedFontPx(app),
      weights: [...FONT_WEIGHTS],
      selectedMin: SELECTED_MIN,
    },
  )
}

/** 筛选胶囊选中项对背后底色的最低对比度（design-spec 第 6 节；12-06 第七轮复测：深色 1.33 一眼看不出选中） */
const SELECTED_MIN = 1.35

const updating = process.env.UI_UPDATE_PENDING === '1'

for (const app of APPS) {
  test(`${app}：运行时的间距、字号、字重在 design-spec 的清单上`, async ({ browser }) => {
    const visits = runtimeVisits(app)
    const page = await openApp(browser, app, visits[0]!)
    const now = emptyApp()
    const broken: string[] = []
    for (const v of visits) {
      if (!(await visit(page, v))) broken.push(`${v.path}（${v.width} 宽）15 秒内没就绪`)
      // 落到子页（/subscription → /subscription/delivery）算打开了；被改写到别处（如桌面的 /me → /subs）不算
      const landed = await page.evaluate(() => location.hash.slice(1).split('?')[0]!)
      const want = v.path.split('?')[0]!
      if (landed !== want && !landed.startsWith(`${want}/`)) broken.push(`${v.path}（${v.width} 宽）被改写成了 ${landed}`)
      const found = await collect(page, app)
      for (const rule of RULES) if (found[rule].length) now[rule][v.path] = found[rule]
    }
    // 打开状态：每个在它最宽的那个宽度查一次，pending.json 里的键是 open:<状态名>
    for (const s of openStates(app)) {
      const width = Math.max(...s.widths)
      const key = `open:${s.name}`
      try {
        const target = await openState(page, s, width)
        await target.evaluate((e) => e.setAttribute('data-ui-scope', ''))
      } catch (e) {
        broken.push(`${key}（${s.path} 点开，${width} 宽）没打开：${String(e).split('\n')[0]}`)
        continue
      }
      const found = await collect(page, app, true)
      for (const rule of RULES) if (found[rule].length) now[rule][key] = found[rule]
    }
    expect(broken, `页面没在假后端上打开：\n${broken.join('\n')}`).toEqual([])

    const pending = readPending()
    if (updating) {
      pending[app] = now
      writeFileSync(PENDING_FILE, `${JSON.stringify(pending, null, 2)}\n`)
      return
    }
    const added: string[] = []
    const gone: string[] = []
    for (const rule of RULES) {
      const pages = new Set([...Object.keys(now[rule]), ...Object.keys(pending[app][rule])])
      for (const path of pages) {
        const known = new Set(pending[app][rule][path] ?? [])
        const seen = new Set(now[rule][path] ?? [])
        for (const s of seen) if (!known.has(s)) added.push(`[${rule}] ${path} ${s}`)
        for (const s of known) if (!seen.has(s)) gone.push(`[${rule}] ${path} ${s}`)
      }
    }
    const lines: string[] = []
    if (added.length) {
      lines.push(
        `${app} 有 ${added.length} 处新的违例（规则见 ${RULE_DOC}；改回令牌与刻度上的值，不往 tests/ui/pending.json 里加）：`,
        ...added.slice(0, 40),
        ...(added.length > 40 ? [`……另有 ${added.length - 40} 处`] : []),
      )
    }
    if (gone.length) {
      lines.push(
        `${app} 有 ${gone.length} 条 tests/ui/pending.json 里记着的违例已经不再出现（规则见 ${RULE_DOC}），把它们从 pending.json 删掉（或 UI_UPDATE_PENDING=1 重写）：`,
        ...gone.slice(0, 40),
        ...(gone.length > 40 ? [`……另有 ${gone.length - 40} 条`] : []),
      )
    }
    expect(lines, lines.join('\n')).toEqual([])
  })
}

// 后台每页标题离面板左边一样远（design-spec-admin 第 10 节「页与页同一左缘」，L3 在假后端上的版本）：
// 同一宽度下逐页量 h1 文字左缘到 <main> 左边的距离，全站只能有一个值。自己起一个显示滚动条的浏览器（无头默认藏滚动条）
test('admin：每页标题离面板左边一样远（1280 / 1440 / 1920 / 2560）', async ({ scrollbars: browser }) => {
  const visits = runtimeVisits('admin')
  const page = await openApp(browser, 'admin', visits[0]!)
  const bad: string[] = []
  for (const width of [1280, 1440, 1920, 2560]) {
    const xs = new Map<string, number>()
    for (const v of visits) {
      await visit(page, { path: v.path, width })
      xs.set(
        v.path,
        await page.evaluate(() => {
          const main = document.querySelector('main')!
          const range = document.createRange()
          range.selectNodeContents(main.querySelector('h1')!)
          return Math.round((range.getBoundingClientRect().left - main.getBoundingClientRect().left) * 10) / 10
        }),
      )
    }
    if (new Set(xs.values()).size > 1) bad.push(`${width} 宽：${[...xs].map(([p, x]) => `${p}=${x}`).join(' ')}`)
  }
  expect(bad, bad.join('\n')).toEqual([])
})

// ⌘K 搜索弹窗输入前后不跳（design-spec 第 6 节「弹层」）：空、逐字输入（实体搜索还在跑）、结果多、结果少、没有结果、清空，
// 逐帧量弹窗边框与输入框。顶边、左边、宽度与输入框的位置大小每一帧都和刚打开时一样（偏差 0）；底边可以跟着结果收放，
// 但每一段移动都要分到几帧里走完：单帧走掉的超过这段总距离的 MAX_STEP 就算跳变。
// 12-06 xiaobai：弹窗随结果伸缩、一下子变矮，看起来在跳。关掉「减少动态效果」与守卫统一注入的停动画样式才看得到过渡
test('admin：⌘K 搜索弹窗输入前后只有底边平滑收放', async ({ browser }) => {
  const MAX_STEP = 0.6
  const page = await openApp(browser, 'admin', { path: '/dash', width: 1280 })
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.evaluate(() => document.querySelectorAll('style').forEach((s) => s.textContent?.includes('transition:none!important') && s.remove()))
  await page.getByRole('button', { name: /^搜索或跳转/ }).click()
  const dialog = page.getByRole('dialog', { name: '搜索与跳转' })
  const input = dialog.getByRole('combobox')
  const list = dialog.getByRole('listbox')
  await expect(input).toBeFocused()
  await page.waitForTimeout(500)
  // 浏览器里每一帧记一次：[边框 top, left, width, bottom, 输入框 top, left, width, height]
  await dialog.evaluate((d) => {
    const w = window as unknown as { __frames: number[][]; __stop: boolean }
    w.__frames = []
    w.__stop = false
    const box = d.firstElementChild!
    const field = d.querySelector('[role="combobox"]')!
    const tick = () => {
      const b = box.getBoundingClientRect()
      const f = field.getBoundingClientRect()
      w.__frames.push([b.top, b.left, b.width, b.bottom, f.top, f.left, f.width, f.height])
      if (!w.__stop) requestAnimationFrame(tick)
    }
    requestAnimationFrame(tick)
  })
  const settle = async () => {
    await expect(list).toHaveAttribute('aria-busy', 'false')
    await page.waitForTimeout(500)
  }
  // 结果多（邮箱）、结果少（只命中页面）、没有结果，最后清空回到快捷跳转
  await input.pressSequentially('example', { delay: 60 })
  await settle()
  for (const q of ['工单', 'zzzz-没有这个', '']) {
    await input.fill(q)
    await settle()
  }
  const frames = await page.evaluate(() => {
    const w = window as unknown as { __frames: number[][]; __stop: boolean }
    w.__stop = true
    return w.__frames
  })
  const first = frames[0]!
  const bad: string[] = []
  const names = ['边框 top', '边框 left', '边框 width', '', '输入框 top', '输入框 left', '输入框 width', '输入框 height']
  frames.forEach((f, n) => names.forEach((name, k) => name && f[k] !== first[k] && bad.push(`第 ${n} 帧 ${name} ${first[k]} → ${f[k]}`)))
  // 底边：连续变化的帧算一段移动，最大的单帧步长不能超过这段总距离的 MAX_STEP
  let run: number[] = []
  const endRun = () => {
    const total = Math.abs(run.reduce((a, b) => a + b, 0))
    const step = Math.max(0, ...run.map(Math.abs))
    if (total > 4 && step > total * MAX_STEP) bad.push(`底边一帧跳了 ${step.toFixed(1)}px（这段共 ${total.toFixed(1)}px，${run.length} 帧）`)
    run = []
  }
  for (let n = 1; n < frames.length; n++) {
    const d = frames[n]![3]! - frames[n - 1]![3]!
    if (Math.abs(d) > 0.01) run.push(d)
    else if (run.length) endRun()
  }
  if (run.length) endRun()
  expect(frames.length, '量到的帧数').toBeGreaterThan(60)
  expect(bad, bad.slice(0, 20).join('\n')).toEqual([])
})

// 列表里同一处的标签各行对齐（design-spec 第 6 节「标签」）：同一类状态标签放在固定位置，不跟在长短不一的文字后面。
// 列表 = 一组上下错开、同标签同类名的兄弟（表格行、列表行、卡片）；同一处 = 从行到标签的那串元素一样（表格再加列号）。
// 不算列表的：各管一块的卡片（ui/Card，页面分区）与 <dl> 里的各项（每行是不同的字段，不是同一类记录）。
// 每行把这一处的标签当一组，量组的左缘离行左边、右缘离行右边：左距各行不同、右距也各行不同，就是跟着前面的文字在走；
// 只有一行带标签时，看它是不是紧跟在按字宽排的文字后面（下面的 follows）。
// 标签 = ui/Tag（类名 tag）与 kit 的 Chip、badge、pill 一类不能点的 span；切换控件（页签、单选组）里的不算。
// 查全站：后台每个页签、分段子页、「高级」面与几种详情页，用户端每页 375 / 1280，再加 pages.ts 的打开状态（弹窗、抽屉）
function misalignedTags(page: Page, scoped = false) {
  return page.evaluate((scoped) => {
    const local = (c: string) => c.replace(/^_(.+?)_[a-z0-9]{5,}(?:_\d+)?$/i, '$1')
    const first = (e: Element) => local(e.className.toString().trim().split(/\s+/)[0] ?? '')
    const step = (e: Element) => `${e.tagName.toLowerCase()}${first(e) ? `.${first(e)}` : ''}${e instanceof HTMLTableCellElement ? `:${e.cellIndex}` : ''}`
    const visible = (e: Element) => {
      const b = e.getBoundingClientRect()
      return b.width > 0 && b.height > 0
    }
    const tags = [...document.querySelectorAll(scoped ? '[data-ui-scope] span' : 'span')].filter(
      (e) => /^(tag|chip|badge|pill)$/.test(first(e)) && !e.hasAttribute('role') && !e.closest('[role="tablist"], [role="radiogroup"], [role="toolbar"]') && visible(e),
    )
    // 键：列表容器 + 行里到标签的路径 → 每行这一处的标签。行要上下错开：并排的兄弟（表格的格、一行里的几段）不算行，接着往上找
    const groups = new Map<Element, Map<string, Map<Element, Element[]>>>()
    for (const tag of tags) {
      const path: string[] = []
      for (let a = tag.parentElement; a?.parentElement && a !== document.body; a = a.parentElement) {
        const kin = [...a.parentElement.children].filter((s) => s.tagName === a!.tagName && first(s) === first(a!) && visible(s))
        if (new Set(kin.map((s) => Math.round(s.getBoundingClientRect().top))).size >= 2) {
          if (first(a) === 'card' || a.parentElement.tagName === 'DL') break
          const slots = groups.get(a.parentElement) ?? new Map<string, Map<Element, Element[]>>()
          groups.set(a.parentElement, slots)
          const key = path.reverse().join(' ')
          const rows = slots.get(key) ?? new Map<Element, Element[]>()
          slots.set(key, rows)
          rows.set(a, [...(rows.get(a) ?? []), tag])
          break
        }
        path.push(step(a))
      }
    }
    // 只有一行带标签时比不出各行差多少，就看它是不是紧跟在文字后面：前一个兄弟是文字（文本节点，或宽度就是字宽的元素），
    // 同一行、相隔 ≤ 16。文字在 grid 的一格里（如 tag-end 的 1fr）时位置由格定，不算跟着字走
    const isTag = (e: Element) => /^(tag|chip|badge|pill)$/.test(first(e))
    const follows = (tag: Element) => {
      let prev = tag.previousSibling
      while (prev && prev.nodeType === Node.TEXT_NODE && !prev.textContent!.trim()) prev = prev.previousSibling
      if (!prev || !tag.parentElement || getComputedStyle(tag.parentElement).display.includes('grid')) return false
      const range = document.createRange()
      if (prev.nodeType === Node.TEXT_NODE) range.selectNode(prev)
      else if (prev instanceof Element && !isTag(prev) && prev.textContent!.trim()) {
        range.selectNodeContents(prev)
        const cs = getComputedStyle(prev)
        const inner = prev.getBoundingClientRect().width - ['paddingLeft', 'paddingRight', 'borderLeftWidth', 'borderRightWidth'].reduce((n, k) => n + parseFloat(cs[k as 'paddingLeft']), 0)
        if (inner - range.getBoundingClientRect().width > 1) return false
      } else return false
      const last = [...range.getClientRects()].pop()
      const t = tag.getBoundingClientRect()
      return last != null && last.top < t.bottom && last.bottom > t.top && t.left - last.right >= -1 && t.left - last.right <= 16
    }
    const bad: string[] = []
    for (const [list, slots] of groups) {
      for (const [key, rows] of slots) {
        const after = [...rows.values()].filter((ts) => follows(ts[0]!))
        if (after.length) {
          bad.push(`${step(list)} > ${step([...rows.keys()][0]!)} ${key}（紧跟在文字后面：${after.map((ts) => (ts[0]!.textContent ?? '').trim()).slice(0, 4).join(' / ')}）`)
          continue
        }
        if (rows.size < 2) continue
        const lefts = new Set<number>()
        const rights = new Set<number>()
        for (const [row, ts] of rows) {
          const r = row.getBoundingClientRect()
          const boxes = ts.map((t) => t.getBoundingClientRect())
          lefts.add(Math.round(Math.min(...boxes.map((b) => b.left)) - r.left))
          rights.add(Math.round(r.right - Math.max(...boxes.map((b) => b.right))))
        }
        if (lefts.size > 1 && rights.size > 1) {
          const texts = [...rows.values()].map((ts) => ts.map((t) => (t.textContent ?? '').trim()).join('+')).slice(0, 4)
          bad.push(`${step(list)} > ${step([...rows.keys()][0]!)} ${key}（${rows.size} 行，左距 ${lefts.size} 种、右距 ${rights.size} 种：${texts.join(' / ')}）`)
        }
      }
    }
    return bad
  }, scoped)
}

for (const app of APPS) {
  test(`${app}：列表里同一处的标签各行对齐（全站）`, async ({ browser }) => {
    const visits = everyPage(app)
    const page = await openApp(browser, app, visits[0]!)
    const bad: string[] = []
    const check = async (where: string, scoped = false) => {
      for (const b of await misalignedTags(page, scoped)) bad.push(`${where}：${b}`)
    }
    // 打开状态先查：逐页走过以后假后端的列表顺序与筛选会变（如用户列表），状态里点的那一行就找不到了
    for (const s of openStates(app)) {
      for (const width of s.widths) {
        try {
          const target = await openState(page, s, width)
          await target.evaluate((e) => e.setAttribute('data-ui-scope', ''))
        } catch (e) {
          bad.push(`open:${s.name}（${width} 宽）没打开：${String(e).split('\n')[0]}`)
          continue
        }
        await check(`open:${s.name}（${width} 宽）`, true)
      }
    }
    for (const v of visits) {
      if (!(await visit(page, v))) bad.push(`${v.path}（${v.width} 宽）15 秒内没就绪`)
      await check(`${v.path}（${v.width} 宽）`)
      // 详情页：点列表第一行进去
      const entry = app === 'admin' ? DETAIL_ENTRIES[v.path] : undefined
      if (entry) {
        try {
          await page.locator(entry).first().click({ timeout: 5000 })
        } catch {
          bad.push(`${v.path} 找不到可点的第一行`)
          continue
        }
        if (!(await visit(page, { path: await page.evaluate(() => location.hash.slice(1)), width: v.width }))) bad.push(`${v.path} 的详情页 15 秒内没就绪`)
        await check(`${v.path} 的第一行详情`)
      }
    }
    expect(bad, `同一处的标签各行位置不一（${RULE_DOC} 第 6 节「标签」：放在固定位置，单独一列或固定在格右端）：\n${bad.join('\n')}`).toEqual([])
  })
}

// 长按确认（design-spec 第 7 节）：单击没按满时，按钮上看得见「按住 N 秒确认」，不是只告诉读屏。两端各取一个危险弹窗
for (const [app, state] of [
  ['customer', 'reseller-destroy'],
  ['admin', 'users-disable'],
] as const) {
  test(`${app}：长按确认按钮单击后看得见要按住`, async ({ browser }) => {
    const s = openStates(app).find((x) => x.name === state)!
    const width = Math.max(...s.widths)
    const page = await openApp(browser, app, { path: s.path, width })
    const box = await openState(page, s, width)
    const hold = box.getByRole('button', { name: /^按住/ }).first()
    await hold.click()
    await expect(hold).toContainText(/按住 [\d.]+ 秒确认/)
    await expect(hold).toBeVisible()
  })
}

// 表格外的列表行长标题折行、不截断（design-spec-admin 第 10 节）：手机没有悬停，截掉的看不到。
// 佣金页待复核是「邮箱 ← 邮箱」加固定在右端的标签，12-06 复测 375 宽 4 行被截
test('admin：列表行不截断（佣金页待复核，375 / 1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/payment/commission', width: 375 })
  for (const width of [375, 1280]) {
    await visit(page, { path: '/payment/commission', width })
    const cut = await page.evaluate(() =>
      [...document.querySelectorAll('main *')]
        .filter((e) => !e.closest('table') && getComputedStyle(e).textOverflow === 'ellipsis' && e.scrollWidth > e.clientWidth + 1)
        .map((e) => (e.textContent ?? '').trim().slice(0, 40)),
    )
    expect(cut, `${width} 宽被截断的列表行文字`).toEqual([])
  }
})

// 工单列表的标题放不下就折到第二行，不截断（design-spec-admin 第 10 节「表格列宽」）。12-06 第七轮复测：「大」档下
// 标题只能一行，余量 0 的标题等待时长多一个字就被截掉。显示滚动条（列表自己的滚动条要占宽），≤ 40 字的标题都要显示全
test('admin：工单列表标题不截断（「大」档 1440、标准 1280、375）', async ({ scrollbars: browser }) => {
  const page = await openApp(browser, 'admin', { path: '/tickets', width: 1280 })
  const cut: string[] = []
  for (const [scale, width] of [['large', 1440], ['standard', 1280], ['standard', 375]] as const) {
    await page.evaluate((s) => localStorage.setItem('pandora-admin-scale', s), scale)
    await page.setViewportSize({ width, height: 900 })
    await page.reload()
    await visit(page, { path: '/tickets', width })
    const titles = await page.evaluate(() =>
      [...document.querySelectorAll('aside[aria-label="工单列表"] a b')]
        .filter((b) => [...(b.textContent ?? '')].length <= 40 && (b.scrollWidth > b.clientWidth + 1 || b.scrollHeight > b.clientHeight + 1))
        .map((b) => b.textContent ?? ''),
    )
    expect(titles.length + (await page.locator('aside[aria-label="工单列表"] a b').count()), `${scale} ${width} 宽工单列表没有行`).toBeGreaterThan(0)
    cut.push(...titles.map((t) => `${scale} ${width} 宽：${t}`))
  }
  expect(cut, '被截断的工单标题').toEqual([])
})

// 用户端列表行（kit Row）不挤也不浪费高度（design-spec 第 6 节「表格与列表」）：文字块离行的上下边 ≥ 8（12-06 xiaobai
// 「说明贴着行的上下边」），标题与说明各一行的行不高于 62（第七轮复测：62 → 71，手机首屏少 1–2 行）。
// 分销中心 › 设置是 xiaobai 指的那两行，账号安全、钱包有一行与两行说明
test('customer：列表行不挤也不浪费高度（375）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/account', width: NARROW })
  const bad: string[] = []
  for (const path of ['/reseller', '/account', '/wallet']) {
    await visit(page, { path, width: NARROW })
    if (path === '/reseller') {
      await page.getByRole('tab', { name: '设置' }).click()
      await expect(page.getByRole('button', { name: /^品牌名/ })).toBeVisible()
    }
    const rows = await page.evaluate(() => {
      const local = (c: string) => c.replace(/^_(.+?)_[a-z0-9]{5,}(?:_\d+)?$/i, '$1')
      const has = (e: Element, name: string) => e.className.toString().split(/\s+/).some((c) => local(c) === name)
      return [...document.querySelectorAll('#root *')]
        .filter((e) => has(e, 'row') && e.parentElement && has(e.parentElement, 'rows'))
        .flatMap((r) => {
          const rt = [...r.children].find((c) => has(c, 'rt'))
          const small = rt?.querySelector('small')
          if (!rt || !small) return []
          const lines = (e: Element) => Math.round(e.getBoundingClientRect().height / parseFloat(getComputedStyle(e).lineHeight))
          const rb = r.getBoundingClientRect()
          const tb = rt.getBoundingClientRect()
          return [{ text: (rt.textContent ?? '').slice(0, 20), h: rb.height, top: tb.top - rb.top, bottom: rb.bottom - tb.bottom, oneLine: lines(small) === 1 && tb.height - small.getBoundingClientRect().height < 2 * parseFloat(getComputedStyle(rt).lineHeight) }]
        })
    })
    if (rows.length === 0) bad.push(`${path} 没找到带说明的列表行`)
    for (const r of rows) {
      if (r.top < 7.5 || r.bottom < 7.5) bad.push(`${path}「${r.text}」文字离上下边 ${r.top.toFixed(1)} / ${r.bottom.toFixed(1)}（要 ≥ 8）`)
      if (r.oneLine && r.h > 62.5) bad.push(`${path}「${r.text}」标题与说明各一行，行高 ${r.h.toFixed(1)}（要 ≤ 62）`)
    }
  }
  expect(bad, bad.join('\n')).toEqual([])
})

// 筛选胶囊（FilterTabs）浅色、深色下选中都看得出，且比上面带框的分段弱一级（design-spec 第 6 节「切换类」）。
// 上面那条运行时检查只跑浅色；第七轮复测深色消息页「全部」选中对背后只有 1.33:1
test('customer：筛选选中浅色、深色都看得出，比分段弱一级（消息页）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/messages', width: NARROW })
  const bad: string[] = []
  for (const theme of ['light', 'dark']) {
    await page.evaluate((t) => localStorage.setItem('pandora-theme', t), theme)
    await page.reload()
    await visit(page, { path: '/messages', width: NARROW })
    const r = await page.evaluate(() => {
      const rgba = (c: string): number[] => {
        const m = (c.match(/[\d.]+/g) ?? ['0', '0', '0', '0']).map(Number)
        return c.startsWith('color(') ? [m[0]! * 255, m[1]! * 255, m[2]! * 255, m[3] ?? 1] : [m[0]!, m[1]!, m[2]!, m[3] ?? 1]
      }
      const backdrop = (e: Element | null): number[] => {
        const layers: number[][] = []
        for (let a = e; a; a = a.parentElement) {
          const c = rgba(getComputedStyle(a).backgroundColor)
          if (c[3]! > 0) layers.push(c)
          if (c[3] === 1) break
        }
        return layers.reverse().reduce((u, t) => [0, 1, 2].map((i) => t[i]! * t[3]! + u[i]! * (1 - t[3]!)), [255, 255, 255])
      }
      const lum = (c: number[]) => {
        const f = (v: number) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4)
        return 0.2126 * f(c[0]!) + 0.7152 * f(c[1]!) + 0.0722 * f(c[2]!)
      }
      const framed = (e: Element) => getComputedStyle(e).boxShadow !== 'none' || parseFloat(getComputedStyle(e).borderTopWidth) > 0
      const groups = [...document.querySelectorAll('[role="radiogroup"]')]
      const filter = groups.find((g) => g.querySelector('[role="radio"]')?.textContent?.trim() === '全部')
      const segment = groups.find((g) => g !== filter && g.textContent?.includes('公告'))
      const on = filter?.querySelector('[role="radio"][aria-checked="true"]')
      if (!filter || !segment || !on) return null
      const [lo, hi] = [lum(backdrop(on)), lum(backdrop(filter.parentElement))].sort((a, b) => a - b)
      return {
        ratio: (hi! + 0.05) / (lo! + 0.05),
        filterFramed: framed(filter),
        segmentFramed: framed(segment),
        onWeight: parseFloat(getComputedStyle(on).fontWeight),
        segmentWeight: parseFloat(getComputedStyle(segment.querySelector('[role="radio"][aria-checked="true"]')!).fontWeight),
      }
    })
    if (!r) {
      bad.push(`${theme}：没找到「通知 / 公告」分段或「全部 / 未读」筛选`)
      continue
    }
    if (r.ratio < SELECTED_MIN) bad.push(`${theme}：「全部」选中对背后 ${r.ratio.toFixed(2)}:1（要 ≥ ${SELECTED_MIN}）`)
    if (r.filterFramed || !r.segmentFramed || r.onWeight >= r.segmentWeight) bad.push(`${theme}：筛选没比分段弱一级（筛选有框 ${r.filterFramed}、分段有框 ${r.segmentFramed}、字重 ${r.onWeight} / ${r.segmentWeight}）`)
  }
  expect(bad, bad.join('\n')).toEqual([])
})

// 订阅导入页（场景与宽度见 pages.ts 的 IMPORT_SCENES）。没有待改清单：一处违例都不许有
test('customer：订阅导入页的间距、字号、字重、对比度在清单上（375 与 1280）', async ({ browser }) => {
  const page = await browser.newPage({ baseURL: baseURL('customer') })
  const bad: string[] = []
  for (const width of IMPORT_WIDTHS) {
    for (const scene of IMPORT_SCENES) {
      await openImport(page, scene, width)
      const found = await collect(page, 'customer')
      for (const rule of RULES) for (const s of found[rule]) bad.push(`[${rule}] ${scene} ${width} ${s}`)
    }
  }
  await page.close()
  expect(bad, `导入页有违例（规则见 ${RULE_DOC}）：\n${bad.join('\n')}`).toEqual([])
})

// 分销礼品卡公共兑换页（首屏）。同导入页：没有待改清单
test('customer：礼品卡兑换页的间距、字号、字重、对比度在清单上（375 与 1280）', async ({ browser }) => {
  const page = await browser.newPage({ baseURL: baseURL('customer') })
  const bad: string[] = []
  for (const width of IMPORT_WIDTHS) {
    await openRedeem(page, width)
    const found = await collect(page, 'customer')
    for (const rule of RULES) for (const s of found[rule]) bad.push(`[${rule}] ${width} ${s}`)
  }
  await page.close()
  expect(bad, `兑换页有违例（规则见 ${RULE_DOC}）：\n${bad.join('\n')}`).toEqual([])
})

// 首屏品牌名（xiaobai 2026-12-06 生产反馈：刷新后侧栏先闪默认的「pandora」，再变成站点自己的「七七云」）。
// 复现配了自定义品牌名的站点：服务端把站点名写进入口页的 <meta name="application-name">（webapp 的 IndexMeta），
// 再把 v1/appearance 一直压着不回，首屏只能靠入口页里的名字。侧栏品牌（SiteBrand → customerBranding）
// 接口没回来时必须用它，不许回落到缺省的 pandora 字标。用旧代码（customerBranding 忽略入口页名字）跑会红。
test('customer：首屏侧栏品牌用服务端写的站点名，不先闪默认名', async ({ browser }) => {
  const BRAND = '七七云'
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 1280, height: 812 }, colorScheme: 'light' })
  const page = await context.newPage()
  // 入口页（pathname 为 / 的那次请求）注入站点名，照面板 IndexMeta 写的那一个 meta
  await page.route(
    (url) => new URL(url).pathname === '/',
    async (route) => {
      const res = await route.fetch()
      const html = (await res.text()).replace('</head>', `  <meta name="application-name" content="${BRAND}" />\n  </head>`)
      await route.fulfill({ response: res, body: html })
    },
  )
  // v1/appearance 一直不回：首屏停在「接口还没回来」，正是生产上刷新的那一刻
  await page.route('**/v1/appearance*', () => {})

  await page.goto('/#/login')
  const { email, password } = MOCK_ACCOUNTS.customer
  const status = await page.evaluate(
    async ({ email, password }) => {
      const r = await fetch('v1/auth/login', { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, password }) })
      if (r.ok) {
        localStorage.setItem('pandora-customer-session', '1')
        localStorage.setItem('pandora-theme', 'light')
      }
      return r.status
    },
    { email, password },
  )
  expect(status, '假后端登录失败').toBe(200)

  await page.goto('/#/subs')
  await page.reload()
  const logo = page.getByRole('link', { name: '我的套餐' }).first()
  await logo.waitFor()
  const text = (await logo.innerText()).trim()
  expect(text.toLowerCase(), `首屏侧栏品牌闪了默认名（看到「${text}」，应是「${BRAND}」）`).not.toContain('pandora')
  expect(text, '首屏侧栏品牌没用服务端写的站点名').toContain(BRAND)
  await context.close()
})

// 浏览器整页翻译（Chrome 自带翻译、翻译插件）把每个文本节点从原处拿掉、换成 <font> 包着的译文，React 记着的还是原节点。
// 这之后 React 往这类文本前面插新节点（按钮进行中的转圈插在「登录」前面）就抛 NotFoundError: insertBefore，整页崩掉。
// 12-10 生产上 Windows Chrome 的用户每次登录失败都报这一条（err-ae573a7d2edf）
test('customer：整页翻译换掉文字后，登录失败照常提示、页面不崩', async ({ browser }) => {
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 1280, height: 812 }, colorScheme: 'light' })
  const page = await context.newPage()
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  await page.goto('/#/login')
  await page.getByLabel('邮箱').fill('nobody@example.test')
  await page.getByLabel('密码', { exact: true }).fill('wrong-password-1')
  const translated = await page.evaluate(() => {
    const walk = document.createTreeWalker(document.getElementById('root')!, NodeFilter.SHOW_TEXT)
    const texts: Text[] = []
    while (walk.nextNode()) if (walk.currentNode.nodeValue?.trim()) texts.push(walk.currentNode as Text)
    for (const t of texts) {
      const font = document.createElement('font')
      font.textContent = `${t.nodeValue} (translated)`
      t.replaceWith(font)
    }
    return texts.length
  })
  expect(translated, '登录页上没有可翻译的文字').toBeGreaterThan(0)
  await page.locator('form button[type=submit]').click()
  await expect(page.getByText('邮箱或密码不正确')).toBeVisible()
  expect(errors, '翻译后提交登录时页面报错').toEqual([])
  await context.close()
})
