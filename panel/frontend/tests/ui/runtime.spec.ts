import { expect, type Page } from '@playwright/test'
import { MOCK_ACCOUNTS } from '../../dev/mock-api.ts'
import { APPS, baseURL, type App } from './env.ts'
import { IMPORT_SCENES, IMPORT_WIDTHS, NARROW, openApp, openImport, openRedeem, openState, openStates, runtimeVisits, visit } from './pages.ts'
import { test } from './test.ts'

// ============================================================================
//  运行时检查（两端）：读浏览器算出的样式，只管看不清就会出事的（.agents/rules/design-spec.md 第 3 节的文字对比度，守卫清单在第 11 节）。
//  源码里看不出来：颜色是令牌、半透明底、祖先 opacity 一层层叠出来的，这里看的是结果：
//  - selected-state：筛选胶囊（FilterTabs）选中项与未选中项分得开，两者叠出来的底色对比 ≥ SELECTED_MIN:1；外框、字重这类外观不查
//  - text-contrast：文字（叠上祖先 opacity）对背后底色 ≥ 4.5:1；禁用的控件、aria-hidden 的装饰与品牌标记、透明的不查
//  不看 svg 里的元素与零尺寸元素。
//  除了每页，还查 pages.ts 的打开状态（弹窗、菜单、下拉、展开）里打开的那一块。没有待改清单：一处违例都不许有。
//  违例签名 = `<标签>.<首个类名> <量到的值>`，CSS Modules 的类名去掉 vite 加的哈希，只留源码里的名字；
//  元素自己没有类名时前面带上最近一个有类名的祖先（`button.tab span contrast=3.90`）
// ============================================================================

// 并行跑（fullyParallel: false 只为截图对比）。假后端只记登录不清，同设备另有 6 次登录后账户页多出「再看 N 条」：用户端「文字对比度…」须排最前（另一路先跑后台几条），也不能用 --repeat-each 压测
test.describe.configure({ mode: 'parallel' })

const RULE_DOC = '.agents/rules/design-spec.md'
const RULES = ['selected-state', 'text-contrast'] as const

/** 在页面里收集一页的违例签名（函数体在浏览器里跑，只能用传进去的参数）；scoped 时只查打开状态标上 data-ui-scope 的那一块 */
function collect(page: Page, app: App, scoped = false) {
  return page.evaluate(
    ({ app, scoped, selectedMin }) => {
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
        'selected-state': new Set<string>(),
        'text-contrast': new Set<string>(),
      }
      // 后台查主区与侧栏；用户端整个应用根；打开状态只查打开的那一块（弹窗挂在 body 下，不在上面两处）
      const roots = scoped
        ? [...document.querySelectorAll('[data-ui-scope]')]
        : app === 'admin'
          ? [document.getElementById('admin-panel'), document.querySelector('aside, nav')]
          : [document.getElementById('root')]
      // 筛选胶囊（ui/FilterTabs，类名 tabs 的 radiogroup）：选中项与未选中项叠出来的底色对比 ≥ SELECTED_MIN:1。
      // 颜色按 rgba / color(srgb …) 逐层往下叠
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
          const on = group.querySelector('[role="radio"][aria-checked="true"]')
          const off = group.querySelector('[role="radio"][aria-checked="false"]')
          if (!on || !off) continue
          const r = ratio(backdrop(on), backdrop(off))
          if (r < selectedMin) found['selected-state'].add(`${sig(on)} 选中对未选中=${r.toFixed(2)}`)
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
      return {
        'selected-state': [...found['selected-state']].sort(),
        'text-contrast': [...found['text-contrast']].sort(),
      }
    },
    { app, scoped, selectedMin: SELECTED_MIN },
  )
}

/** 筛选胶囊选中项与未选中项底色的最低对比度（12-06 第七轮复测：深色 1.33 一眼看不出选中） */
const SELECTED_MIN = 1.35

for (const app of APPS) {
  test(`${app}：文字对比度与筛选选中态（每页与打开状态）`, async ({ browser }) => {
    const visits = runtimeVisits(app)
    const page = await openApp(browser, app, visits[0]!)
    const bad: string[] = []
    const broken: string[] = []
    for (const v of visits) {
      if (!(await visit(page, v))) broken.push(`${v.path}（${v.width} 宽）15 秒内没就绪`)
      // 落到子页（/subscription → /subscription/delivery）算打开了；被改写到别处（如桌面的 /me → /subs）不算
      const landed = await page.evaluate(() => location.hash.slice(1).split('?')[0]!)
      const want = v.path.split('?')[0]!
      if (landed !== want && !landed.startsWith(`${want}/`)) broken.push(`${v.path}（${v.width} 宽）被改写成了 ${landed}`)
      // 页面分包没取到或渲染抛错时外框照常、只有内容区是错误提示：不拦的话下面查的是那句提示的对比度，整页坏了也是绿的
      if ((await page.getByText('页面出错了', { exact: true }).count()) > 0) broken.push(`${v.path}（${v.width} 宽）落进了错误边界`)
      const found = await collect(page, app)
      for (const rule of RULES) for (const sig of found[rule]) bad.push(`[${rule}] ${v.path} ${sig}`)
    }
    // 打开状态：每个在它最宽的那个宽度查一次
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
      for (const rule of RULES) for (const sig of found[rule]) bad.push(`[${rule}] ${key} ${sig}`)
    }
    expect(broken, `页面没在假后端上打开：\n${broken.join('\n')}`).toEqual([])
    expect(bad, `${app} 有 ${bad.length} 处违例（规则见 ${RULE_DOC}）：\n${bad.slice(0, 40).join('\n')}`).toEqual([])
  })
}

// 12-28 xiaobai 录屏：知识库编辑弹窗里拖选文字，拖到弹窗外松手，弹窗被当成「点了遮罩」关掉。
// 按下在面板里、松开在遮罩上时 click 派给 <dialog> 自身（ui/useModalDialog.ts 的 useBackdropDismiss）
test('admin：弹窗里拖选文字拖到外面松手不关，点遮罩照旧关（知识库，1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/content/kb', width: 1280 })
  await page.getByRole('row').nth(1).click()
  const dialog = page.locator('dialog[open]')
  // 先出加载占位弹窗，正文框出来才是编辑弹窗；在正文框里按下，拖到遮罩上松手
  const body = dialog.locator('textarea').first()
  await expect(body).toBeVisible()
  await body.hover({ position: { x: 40, y: 20 } })
  await page.mouse.down()
  await page.mouse.move(10, 450, { steps: 5 })
  await page.mouse.up()
  // 关弹窗是改地址，hashchange 之后才卸掉：等一会儿再看
  await page.waitForTimeout(300)
  await expect(dialog).toHaveCount(1)
  await page.mouse.click(10, 450)
  await expect(dialog).toHaveCount(0)
})

// ⌘K 搜索弹窗输入前后不跳：空、逐字输入（实体搜索还在跑）、结果多、结果少、没有结果、清空，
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
  // 浏览器里每一帧记一次：[边框 top, left, width, bottom, 输入框 top, left, width, height, 帧时间 ms]
  await dialog.evaluate((d) => {
    const w = window as unknown as { __frames: number[][]; __stop: boolean }
    w.__frames = []
    w.__stop = false
    const box = d.firstElementChild!
    const field = d.querySelector('[role="combobox"]')!
    const tick = (ts: number) => {
      const b = box.getBoundingClientRect()
      const f = field.getBoundingClientRect()
      w.__frames.push([b.top, b.left, b.width, b.bottom, f.top, f.left, f.width, f.height, ts])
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
  // 底边：连续变化的帧算一段移动。一帧走完的是跳变；否则单帧步长不超过总距离的 1 − (1 − MAX_STEP)^这一帧经过的帧数
  // （掉帧时一帧顶几帧：CI 上 140ms 的过渡只量到 5、6 帧，掉一帧就走六成，固定 MAX_STEP 在 12-25、12-28 两次误报）
  const allowed = (dt: number) => 1 - (1 - MAX_STEP) ** Math.max(1, dt / (1000 / 60))
  let run: { d: number; dt: number }[] = []
  const endRun = () => {
    const total = Math.abs(run.reduce((a, b) => a + b.d, 0))
    const s = run.find((x) => Math.abs(x.d) > total * allowed(x.dt)) ?? (run.length === 1 ? run[0] : undefined)
    if (total > 4 && s) bad.push(`底边一帧跳了 ${Math.abs(s.d).toFixed(1)}px（这段共 ${total.toFixed(1)}px，${run.length} 帧，这一帧 ${s.dt.toFixed(0)}ms）`)
    run = []
  }
  for (let n = 1; n < frames.length; n++) {
    const d = frames[n]![3]! - frames[n - 1]![3]!
    if (Math.abs(d) > 0.01) run.push({ d, dt: frames[n]![8]! - frames[n - 1]![8]! })
    else if (run.length) endRun()
  }
  if (run.length) endRun()
  expect(frames.length, '量到的帧数').toBeGreaterThan(60)
  expect(bad, bad.slice(0, 20).join('\n')).toEqual([])
})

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

// 表格外的列表行长标题折行、不截断（design-spec 第 6 节「公共约定」）：手机没有悬停，截掉的看不到。
// 佣金页待复核是「邮箱 ← 邮箱」加固定在右端的标签，12-06 复测 375 宽 4 行被截
test('admin：列表行不截断（佣金页待复核，375 / 1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/payment/review', width: 375 })
  for (const width of [375, 1280]) {
    await visit(page, { path: '/payment/review', width })
    const cut = await page.evaluate(() =>
      [...document.querySelectorAll('main *')]
        .filter((e) => !e.closest('table') && getComputedStyle(e).textOverflow === 'ellipsis' && e.scrollWidth > e.clientWidth + 1)
        .map((e) => (e.textContent ?? '').trim().slice(0, 40)),
    )
    expect(cut, `${width} 宽被截断的列表行文字`).toEqual([])
  }
})

// 手机上行右侧的按钮放不下就落到下一行，不挤主文。行在桌面共用列宽，12-24 发现手机上也共用：
// 主题页有一行带「激活」加菜单，三行的名字都只剩 146 宽，「默认 · 森林绿」折成 5 行
test('admin：手机上列表行的主文不被右侧按钮挤窄（主题、Webhook，375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/system/theme', width: 375 })
  for (const path of ['/system/theme', '/system/hooks']) {
    await visit(page, { path, width: 375 })
    const narrow = await page.evaluate(() =>
      [...document.querySelectorAll('main [role="list"] > [role="listitem"]')]
        .map((row) => ({ title: (row.querySelector('b')?.textContent ?? '').trim().slice(0, 20), share: (row.querySelector('b')?.parentElement?.getBoundingClientRect().width ?? 0) / row.getBoundingClientRect().width }))
        .filter((row) => row.share > 0 && row.share < 0.55),
    )
    expect(narrow, `${path} 主文不到行宽 55% 的行`).toEqual([])
  }
})

// 打款动钱、撤不回，只有长按能提交：弹窗里只有一个输入框时，浏览器缺省按回车就提交表单
test('admin：打款弹窗里按回车不提交，长按才提交', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/payment/withdraw', width: 1280 })
  const paid: string[] = []
  // 只数请求、不放给假后端：别的用例还要用这几笔待处理的提现
  await page.route('**/v1/withdrawals/*/paid', (route) => {
    paid.push(route.request().url())
    return route.fulfill({ json: { status: 'paid' } })
  })
  await page.getByRole('row', { name: /支付宝/ }).first().getByRole('button', { name: '记录打款' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('转账流水号').fill('TX-1')
  await dialog.getByLabel('转账流水号').press('Enter')
  await page.waitForTimeout(300)
  expect(paid).toHaveLength(0)
  await dialog.getByRole('button', { name: '按住记录打款' }).hover()
  await page.mouse.down()
  await expect.poll(() => paid.length).toBe(1)
  await page.mouse.up()
})

// 工单列表的标题放不下就折到第二行，不截断（design-spec 第 6 节「公共约定」）。12-06 第七轮复测：「大」档下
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

// 上面那条运行时检查只跑浅色、只认 FilterTabs。消息页的切换是 components/ui 的 Segmented，选中底是一个单独的滑块，
// 量滑块对底槽，浅色深色都要分得开；12-06 第七轮复测深色只有 1.33:1，一眼看不出选中。
// 颜色画到画布上逐层叠，oklab、color-mix 算出来的也读得准
test('customer：筛选选中浅色、深色都看得出（消息页）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/messages', width: NARROW })
  const bad: string[] = []
  for (const theme of ['light', 'dark']) {
    await page.evaluate((t) => localStorage.setItem('pandora-theme', t), theme)
    await page.reload()
    await visit(page, { path: '/messages', width: NARROW })
    const r = await page.evaluate(() => {
      const pen = document.createElement('canvas').getContext('2d', { willReadFrequently: true })!
      const backdrop = (e: Element): number[] => {
        const layers: string[] = []
        for (let a: Element | null = e; a; a = a.parentElement) layers.unshift(getComputedStyle(a).backgroundColor)
        for (const c of ['#fff', ...layers]) {
          pen.fillStyle = c
          pen.fillRect(0, 0, 1, 1)
        }
        return [...pen.getImageData(0, 0, 1, 1).data].slice(0, 3)
      }
      const lum = (c: number[]) => {
        const f = (v: number) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4)
        return 0.2126 * f(c[0]!) + 0.7152 * f(c[1]!) + 0.0722 * f(c[2]!)
      }
      const group = document.querySelector('[role="radiogroup"][data-slot="segmented"]')
      const thumb = group?.querySelector('[data-slot="segmented-thumb"]')
      if (!group || !thumb) return null
      const [lo, hi] = [lum(backdrop(thumb)), lum(backdrop(group))].sort((a, b) => a - b)
      return (hi! + 0.05) / (lo! + 0.05)
    })
    if (r === null) bad.push(`${theme}：没找到「通知 / 未读 / 公告」切换的选中块`)
    else if (r < SELECTED_MIN) bad.push(`${theme}：选中块对底槽 ${r.toFixed(2)}:1（要 ≥ ${SELECTED_MIN}）`)
  }
  expect(bad, bad.join('\n')).toEqual([])
})

// 订阅导入页（场景与宽度见 pages.ts 的 IMPORT_SCENES）与礼品卡兑换页首屏（redeem）：同上面两条检查
test('customer：订阅导入页与礼品卡兑换页的文字对比度与筛选选中态（375 与 1280）', async ({ browser }) => {
  const page = await browser.newPage({ baseURL: baseURL('customer') })
  const bad: string[] = []
  for (const width of IMPORT_WIDTHS) {
    for (const scene of IMPORT_SCENES) {
      await openImport(page, scene, width)
      const found = await collect(page, 'customer')
      for (const rule of RULES) for (const s of found[rule]) bad.push(`[${rule}] ${scene} ${width} ${s}`)
    }
    await openRedeem(page, width)
    const found = await collect(page, 'customer')
    for (const rule of RULES) for (const s of found[rule]) bad.push(`[${rule}] redeem ${width} ${s}`)
  }
  await page.close()
  expect(bad, `导入页、兑换页有违例（规则见 ${RULE_DOC}）：\n${bad.join('\n')}`).toEqual([])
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

// 登录过的人冷启动：脚本到齐后、恢复登录还没回来的那一刻，占位是入口页里那份外框剪影（shell/BootSkeleton 把它复制进来），不是整屏空白。
// 把 v1/auth/refresh 一直压着不回，页面就停在这一刻。复制没发生、或入口页里那份标记被删了，占位里没有灰条，这条会红。
for (const app of APPS) {
  test(`${app}：冷启动恢复登录时画外框剪影，不是空白`, async ({ browser }) => {
    const context = await browser.newContext({ baseURL: baseURL(app), viewport: { width: 1280, height: 812 }, colorScheme: 'light' })
    const page = await context.newPage()
    await page.goto('/#/login')
    await page.evaluate((key) => localStorage.setItem(key, '1'), `pandora-${app}-session`)
    await page.route('**/v1/auth/refresh', () => {})
    await page.reload()
    const skeleton = page.locator('.boot-skel[data-on]')
    await skeleton.waitFor({ state: 'attached' })
    expect(await skeleton.getAttribute('aria-label')).toBe('正在恢复登录')
    expect(await skeleton.locator('i').count(), '占位里没有灰条：入口页的剪影没被复制进来').toBeGreaterThan(5)
    expect(await page.locator('.boot-skel').count(), '入口页里静态的那份应已被 React 的占位换掉，只剩一份').toBe(1)
    await context.close()
  })
}

// 发版后还开着的旧标签页：点进没加载过的页面，分包（脚本或样式）已被新哈希替换，vite 先发 vite:preloadError 再抛错。
// 两个入口都要接住这个事件、整页刷新一次拿新版本，不能让人看到「页面出错了」（12-24：用户端入口没接，生产上有人在钱包、分销页撞到）。
// 在页面上打个记号再发事件：页面刷新了记号就没了。
for (const app of APPS) {
  test(`${app}：旧标签页取不到分包时自己刷新一次`, async ({ browser }) => {
    const context = await browser.newContext({ baseURL: baseURL(app), viewport: { width: 1280, height: 812 } })
    const page = await context.newPage()
    await page.goto('/#/login')
    await page.getByRole('button', { name: '登录', exact: true }).waitFor()
    const handled = await page.evaluate(() => {
      Object.assign(window, { __beforeReload: true })
      const event = new Event('vite:preloadError', { cancelable: true })
      window.dispatchEvent(event)
      return event.defaultPrevented
    })
    expect(handled, '没人接 vite:preloadError：分包取不到时会直接抛错进错误边界').toBe(true)
    await expect.poll(() => page.evaluate(() => '__beforeReload' in window).catch(() => true), { message: '页面没有刷新', timeout: 5000 }).toBe(false)
    await context.close()
  })
}

// 浮层（下拉列表、表格里浮起来的行菜单）按触发按钮在视口里的位置定位，外面一滚动就对不上，所以收起。
// 但滚动事件比滚动本身晚一帧：页面刚滚完就点开时，那条迟到的事件不能把刚打开的浮层关掉（12-24：新建工单的「关联订单」点开即收）。
// 按钮没动就不收，真动了照旧收。滚动和点击放在同一个任务里，就是「事件晚于打开」。
for (const [app, path, width, height, role, name, popup, what] of [
  ['customer', '/tickets', 375, 812, 'combobox', '关联订单（可选）', 'listbox', '下拉'],
  ['admin', '/marketing/coupons', 1280, 420, 'button', / 的操作$/, 'menu', '行菜单'],
] as const) {
  test(`${app}：页面刚滚完就点开的${what}不自己收起，之后真滚动了才收`, async ({ browser }) => {
    const page = await openApp(browser, app, { path, width })
    await page.setViewportSize({ width, height })
    if (app === 'customer') await page.getByRole('link', { name: /提交新工单/ }).first().click()
    const trigger = page.getByRole(role, { name }).first()
    const layer = page.getByRole(popup)
    const frames = () => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))))
    /** 把按钮滚到视口另一头（要的话同一个任务里点它），回它挪了多少 */
    const scroll = (block: 'start' | 'end', click: boolean) =>
      trigger.evaluate(
        (el, [block, click]) => {
          const top = el.getBoundingClientRect().top
          el.scrollIntoView({ block })
          if (click) (el as HTMLElement).click()
          return Math.abs(el.getBoundingClientRect().top - top)
        },
        [block, click] as const,
      )
    await scroll('start', false)
    await frames()
    expect(await scroll('end', true), '页面没滚起来，这条什么都没测到').toBeGreaterThan(1)
    await frames()
    await expect(layer, '迟到的滚动事件把刚打开的浮层关了').toBeVisible()
    expect(await scroll('start', false)).toBeGreaterThan(1)
    await expect(layer, '按钮滚走了，浮层还留在原处').toBeHidden()
  })
}

// 系统开了「减少动态效果」的人也要看得见加载占位。灰条起始是透明的、靠一段动画显形（晚 0.3 秒出现，加载快就不闪），
// 所以谁用一条全局的 animation: none 关动画，占位就一直透明，加载期间整页空白（12-24：后台登录页样式里有这样一条，对整个后台生效）。
// 先进外框，再把之后的接口都压着不回、换到另一页：那一页停在加载中，量它的占位叠出来的不透明度。
for (const [app, first, next] of [
  ['admin', '/', '/users'],
  ['customer', '/subs', '/orders'],
] as const) {
  test(`${app}：减少动态效果下加载占位看得见`, async ({ browser }) => {
    const context = await browser.newContext({ baseURL: baseURL(app), viewport: { width: 1280, height: 812 }, colorScheme: 'light', reducedMotion: 'reduce' })
    const page = await context.newPage()
    await page.goto('/#/login')
    const status = await page.evaluate(
      async ({ app, email, password }) => {
        const r = await fetch('v1/auth/login', { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, password }) })
        if (r.ok) localStorage.setItem(`pandora-${app}-session`, '1')
        return r.status
      },
      { app, ...MOCK_ACCOUNTS[app] },
    )
    expect(status, '假后端登录失败').toBe(200)
    await page.goto(`/#${first}`)
    await page.reload()
    await page.locator('h1').first().waitFor()
    await page.route('**/v1/**', () => {})
    await page.evaluate((path) => (window.location.hash = path), next)
    const placeholder = page.locator('[role="status"]:not(.boot-skel)').first()
    await placeholder.waitFor()
    await page.waitForTimeout(700)
    const seen = await placeholder.evaluate((root) => {
      let bars = 0
      let opacity = 0
      for (const el of root.querySelectorAll('*')) {
        if (getComputedStyle(el).backgroundColor === 'rgba(0, 0, 0, 0)' || el.getClientRects().length === 0) continue
        let o = 1
        for (let a: Element | null = el; a && a !== root.parentElement; a = a.parentElement) o *= Number(getComputedStyle(a).opacity)
        bars += 1
        opacity = Math.max(opacity, o)
      }
      return { bars, opacity }
    })
    expect(seen.bars, '加载占位里没有画出来的块').toBeGreaterThan(0)
    expect(seen.opacity, '加载占位是透明的：减少动态效果下动画被关掉，灰条没显形').toBeGreaterThan(0.5)
    await context.close()
  })
}

// 手机上弹窗不能比屏幕宽。弹窗里有一条不换行的长内容（登录链接）时，遮罩的网格列被它撑宽，
// 「在新设备上登录」在 375 宽的手机上有 592 宽，右半边在屏幕外（12-24）。
test('customer：手机上弹窗不比屏幕宽', async ({ browser }) => {
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 375, height: 812 }, colorScheme: 'light' })
  const page = await context.newPage()
  await page.goto('/#/login')
  const status = await page.evaluate(async ({ email, password }) => {
    const r = await fetch('v1/auth/login', { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, password }) })
    if (r.ok) localStorage.setItem('pandora-customer-session', '1')
    return r.status
  }, MOCK_ACCOUNTS.customer)
  expect(status, '假后端登录失败').toBe(200)
  await page.goto('/#/account')
  await page.reload()
  await page.getByRole('button', { name: '在新设备上登录' }).click()
  const dialog = page.getByRole('dialog', { name: '在新设备上登录' })
  await dialog.getByText('复制').waitFor()
  // role=dialog 是铺满屏幕的遮罩，量它里面的面板
  const box = await dialog.evaluate((d) => {
    const r = d.firstElementChild!.getBoundingClientRect()
    return { left: r.left, right: r.right, viewport: document.documentElement.clientWidth }
  })
  expect(box.left, '弹窗左边在屏幕外').toBeGreaterThanOrEqual(0)
  expect(box.right, '弹窗右边在屏幕外').toBeLessThanOrEqual(box.viewport)
  await context.close()
})

// 两步验证的密钥以后端最后写入的那把为准。关掉弹层再打开时上一次签发还没到，两个请求并行就可能先发的后到，
// 盖掉页面上显示的这把，动态码怎么输都不对（12-24）。第一次没回来之前，第二次不能发出去。
test('customer：两步验证关掉重开，签发排队不并行', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/account', width: 375 })
  let sent = 0
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  await page.route('**/v1/me/two-factor/setup', async (route) => {
    sent += 1
    if (sent === 1) await held
    await route.continue()
  })
  const row = page.getByRole('button', { name: /^两步验证/ })
  const dialog = page.getByRole('dialog', { name: '开启两步验证' })
  await row.click()
  await dialog.getByRole('button', { name: '取消' }).click()
  await expect(dialog).toBeHidden()
  await row.click()
  await expect(dialog).toBeVisible()
  await page.waitForTimeout(500)
  expect(sent, '第一次签发还没回来，第二次就发出去了').toBe(1)
  release()
  await expect(dialog.getByRole('img', { name: /二维码/ })).toBeVisible()
  expect(sent).toBe(2)
})

// 不能关的弹窗连按 Esc 也不关。中间没有别的操作时，浏览器第二次 Esc 会跳过 cancel 直接关掉 <dialog>，
// 页面还以为它开着，之后点「配置」再也打不开（12-24，邮件设置改了一半连按两次 Esc）。
test('admin：有没保存的内容时连按 Esc 弹窗还在，取消后能重开', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/system/notify', width: 1280 })
  const open = page.locator('[data-focus=mail]').getByRole('button', { name: '配置' })
  await open.click()
  const dialog = page.getByRole('dialog', { name: 'SMTP 邮件' })
  await dialog.getByLabel('服务器').pressSequentially('x')
  for (let i = 0; i < 3; i++) await page.keyboard.press('Escape')
  await expect(dialog).toBeVisible()
  await expect(dialog.getByLabel('服务器')).toHaveValue(/x/)
  await dialog.getByRole('button', { name: '取消' }).click()
  await expect(dialog).toBeHidden()
  await open.click()
  await expect(dialog).toBeVisible()
})

// 换页签的动效不由 JS 一帧帧改写样式。点下去的那一刻页面正在挂新内容、主线程忙，JS 算的进场和滑动在这时掉帧：
// 12-24 用户在 90Hz 的手机上看到选购页换页签只有每秒 50 来次更新，像 30 帧。改成 CSS 动画（合成线程播）以后，
// 换一次页签只有选中块对位时写一次 style；之前卡片进场、价格、选中块都由 motion 逐帧写，一次 58 到 350 次。
// 也查选中块滑完停在选中项上（它是量出来的位置，量错了看着就是选中了别的一项）。
test('customer：选购页换页签不逐帧改写样式，选中块停在选中项上', async ({ browser }) => {
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 375, height: 812 }, colorScheme: 'light' })
  const page = await context.newPage()
  await page.goto('/#/login')
  const status = await page.evaluate(async ({ email, password }) => {
    const r = await fetch('v1/auth/login', { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ email, password }) })
    if (r.ok) localStorage.setItem('pandora-customer-session', '1')
    return r.status
  }, MOCK_ACCOUNTS.customer)
  expect(status, '假后端登录失败').toBe(200)
  await page.goto('/#/plans')
  await page.reload()
  const group = page.getByRole('radiogroup', { name: '套餐类型' })
  const tabs = group.getByRole('radio')
  await tabs.first().waitFor()
  await page.locator('[data-slot="offers"]').first().waitFor()
  const count = await tabs.count()
  expect(count, '选购页的页签少于两个，换不了').toBeGreaterThan(1)
  // 从最后一个页签换回第一个，每个都换到一次
  for (const i of [...Array(count).keys()].slice(1).concat(0)) {
    await page.evaluate(() => {
      const w = window as unknown as { __styleWrites: number; __styleWatch: MutationObserver }
      w.__styleWrites = 0
      w.__styleWatch = new MutationObserver((list) => (w.__styleWrites += list.length))
      w.__styleWatch.observe(document.querySelector('main')!, { attributes: true, attributeFilter: ['style'], subtree: true })
    })
    await tabs.nth(i).click()
    await page.waitForTimeout(700)
    const seen = await group.evaluate((el) => {
      const w = window as unknown as { __styleWrites: number; __styleWatch: MutationObserver }
      w.__styleWatch.disconnect()
      const on = el.querySelector('[aria-checked="true"]')!.getBoundingClientRect()
      const thumb = el.querySelector('[data-slot="segmented-thumb"]')?.getBoundingClientRect()
      return { writes: w.__styleWrites, on: [on.left, on.right], thumb: thumb ? [thumb.left, thumb.right] : null }
    })
    const name = await tabs.nth(i).textContent()
    expect(seen.writes, `换到「${name}」时 style 被改写 ${seen.writes} 次：有动效在由 JS 逐帧算，改用 CSS 动画（design-spec.md 第 13 节）`).toBeLessThanOrEqual(10)
    expect(seen.thumb, '分段选择没有画选中块').not.toBeNull()
    expect(Math.abs(seen.thumb![0]! - seen.on[0]!), `换到「${name}」后选中块左边没对上选中项`).toBeLessThanOrEqual(1.5)
    expect(Math.abs(seen.thumb![1]! - seen.on[1]!), `换到「${name}」后选中块右边没对上选中项`).toBeLessThanOrEqual(1.5)
  }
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

// 验证框（Turnstile、reCAPTCHA v2）画在一个容器里；页面换一步会把容器卸掉再挂一个新的。只在组件第一次挂上时画的话，
// 找回密码点「改邮箱或重发」、邮件链接登录的「重新发送」页上验证框就没了，令牌拿不到，发不出去（12-24 登录线程报、假脚本复现）
test('customer：开了人机验证时，换一步以后验证框还在', async ({ browser }) => {
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 390, height: 812 }, colorScheme: 'light' })
  const page = await context.newPage()
  // 假的 Turnstile：render 时往容器里放一个按钮，点了就回调令牌
  await page.route('**/turnstile/v0/api.js*', (route) =>
    route.fulfill({
      contentType: 'application/javascript',
      body: `window.turnstile = {
        render(el, o) { const b = document.createElement('button'); b.type = 'button'; b.textContent = '我是真人'; b.onclick = () => o.callback('fake-token'); el.appendChild(b); return String(Math.random()) },
        reset() {}, remove() {} }`,
    }),
  )
  await page.route('**/v1/signup-config', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...((await response.json()) as object), captcha: { provider: 'turnstile', site_key: 'fake-site-key' } } })
  })
  const widget = page.getByRole('button', { name: '我是真人' })

  await page.goto('/#/login')
  await page.getByText('忘记密码？').click()
  await page.getByLabel('邮箱').fill('user@example.test')
  await widget.click()
  await page.getByRole('button', { name: '发送验证码' }).click()
  await page.getByText('改邮箱或重发').click()
  await expect(page.getByRole('button', { name: '发送验证码' })).toBeVisible()
  await expect(widget, '找回密码点「改邮箱或重发」后验证框没了').toBeVisible()
  // 令牌一次一个：没重新过验证就发，停在这一步并说明原因
  await page.getByRole('button', { name: '发送验证码' }).click()
  await expect(page.getByText('请先完成人机验证')).toBeVisible()

  await page.goto('/#/login')
  await page.reload()
  await page.getByText('用邮件链接登录').click()
  await page.getByLabel('邮箱').fill('user@example.test')
  await widget.click()
  await page.getByRole('button', { name: '发送登录链接' }).click()
  await expect(page.getByText('去邮箱点开链接')).toBeVisible()
  await expect(widget, '邮件链接登录发出后的「重新发送」页上没有验证框').toBeVisible()
  await context.close()
})

// 保存条的「保存」要等确认框的答复。等着的时候别人改了同一份设置，表单按新版本重建、确认框跟着没了；
// 那次答复没人给的话，保存条一直停在「保存中」，这一页再也存不了（12-24 合入前审查发现）
test('admin：确认框开着时设置被别人改了，这次按没保存算，之后还能保存', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/system/notify', width: 1280 })
  let revision = 1
  await page.route('**/v1/node-defense/settings', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...((await response.json()) as object), revision } })
  })
  await page.goto('/#/security/protect/node?view=settings')
  const save = page.getByRole('button', { name: '保存并下发', exact: true })
  const dialog = page.getByRole('dialog', { name: '保存防御开关？' })
  await page.getByRole('radio', { name: /标准（推荐）/ }).click()
  await save.click()
  await expect(dialog).toBeVisible()
  // 数据过期后窗口重新聚焦会重取：读到别人存的新版本（假后端冻结了页面时钟，往后拨 3 分钟）
  revision = 2
  await page.evaluate(() => {
    const now = Date.now()
    Date.now = () => now + 180_000
    window.dispatchEvent(new Event('visibilitychange'))
  })
  await expect(page.getByText('这份设置刚被改过')).toBeVisible()
  await expect(dialog).toBeHidden()
  await page.getByRole('radio', { name: /标准（推荐）/ }).click()
  await save.click()
  await expect(dialog, '保存条卡在「保存中」，点保存没有反应').toBeVisible()
})

// 立案成功后抽屉自动进案件。结果回来前已经换到别的账号时不能跳：不然停用、恢复点下去动的是上一个账号（12-24 合入前审查发现）
test('admin：立案还没返回就换了账号，抽屉不跳进上一个账号的案件', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/security/todo/behavior', width: 1280 })
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  await page.route('**/v1/guard/cases', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback()
    await held
    const at = '2026-12-04T06:00:00Z'
    const { user_id } = route.request().postDataJSON() as { user_id: string }
    await route.fulfill({ status: 201, json: { id: 'case-a', user_id, email: 'suspect.leak@example.test', status: 'open', title: '', note: '', opened_at: at, updated_at: at, closed_at: null, revision: 1, snapshots: 0 } })
  })
  const table = page.getByRole('table', { name: '行为判定' })
  const drawer = page.getByRole('dialog')
  await table.getByRole('button', { name: 'suspect.leak@example.test' }).click()
  await drawer.getByRole('button', { name: '立案' }).click()
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  await table.getByRole('button', { name: 'reseller@example.test' }).click()
  await expect(drawer.getByRole('button', { name: '立案' })).toBeVisible()
  release()
  await expect(page.getByText('已立案')).toBeVisible()
  await expect(drawer.getByRole('heading', { name: 'reseller@example.test' }), '抽屉跳进了上一个账号的案件').toBeVisible()
})
