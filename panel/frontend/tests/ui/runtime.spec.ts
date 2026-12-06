import { expect, test, type Page } from '@playwright/test'
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { FONT_WEIGHTS, SPACE_LADDER, allowedFontPx } from '../../src/styles/design-tokens.ts'
import { APPS, type App } from './env.ts'
import { openApp, openState, openStates, runtimeVisits, visit } from './pages.ts'

// ============================================================================
//  运行时检查（两端）：读浏览器算出的样式，规则见 .agents/rules/design-spec.md，清单只从 src/styles/design-tokens.ts 取。
//  源码守卫（tests/tokens.test.ts）只看写下来的值，拦不住组件默认值、calc 与令牌叠出来的值、元素自带的浏览器默认边距；
//  这里看的是结果：
//  - spacing：padding / margin / gap 在 SPACE_LADDER 上。放行的只有几何尺寸：搜索框给放大镜留的 30、单位后缀按字数
//    算出的右内距、仪表盘横轴与纵轴刻度对齐、读屏专用元素的 -1px、用 1px gap 画的发丝分隔线（图表柱段），
//    以及 auto 外边距算出来的剩余空间（> 32 或非整数的 margin）
//  - font-size：在这一端的 allowedFontPx 上；font-weight：在 FONT_WEIGHTS 上。只看直接含非空白文字的元素
//  - control-height：搜索框同一行的下拉与按钮和搜索框同高（分段、页签这类切换控件不算）
//  不看 svg 里的元素、零尺寸元素与 display: contents。
//  除了每页，还查 pages.ts 的打开状态（弹窗、菜单、下拉、展开）里打开的那一块，记在 pending.json 的 open:<状态名> 下。
//  已知还没收完的写在 pending.json（端 → 规则 → 页面或打开状态 → 违例签名），只许变短：多出来的是新违例，判红；
//  记着的已经不再出现也判红，提示把它删掉。UI_UPDATE_PENDING=1 时按这次的结果重写 pending.json，不判。
//  签名 = `<标签>.<首个类名> <属性>=<值>`，CSS Modules 的类名去掉 vite 加的哈希，只留源码里的名字，免得每次改样式都变；
//  元素自己没有类名时前面带上最近一个有类名的祖先（`button.tab span fontWeight=500`）
// ============================================================================

const RULE_DOC = '.agents/rules/design-spec.md'
const PENDING_FILE = join(dirname(fileURLToPath(import.meta.url)), 'pending.json')
const RULES = ['spacing', 'font-size', 'font-weight', 'control-height'] as const
type Rule = (typeof RULES)[number]
/** 端 → 规则 → 页面 → 排好序的签名 */
type Pending = Record<App, Record<Rule, Record<string, string[]>>>

const emptyApp = (): Record<Rule, Record<string, string[]>> => ({
  spacing: {},
  'font-size': {},
  'font-weight': {},
  'control-height': {},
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
    ({ app, scoped, ladder, fontPx, weights }) => {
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
      return {
        spacing: [...found.spacing].sort(),
        'font-size': [...found['font-size']].sort(),
        'font-weight': [...found['font-weight']].sort(),
        'control-height': [...found['control-height']].sort(),
      }
    },
    {
      app,
      scoped,
      ladder: [...SPACE_LADDER],
      fontPx: allowedFontPx(app),
      weights: [...FONT_WEIGHTS],
    },
  )
}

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
