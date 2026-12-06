import { grant, newUser, subscriptionsOf, type User } from './api.ts'
import { card, expect, go, narrowShot, openAdmin, openCustomer, payByCashier, seen, step, test, text, submit } from './fixtures.ts'
import { chromium, type Locator, type Page } from '@playwright/test'

// ============================================================================
//  后台（C1–C4 与赠送）：人工开单弹窗。入口是用户抽屉「为其开单」跳的约定地址
//  #/billing/orders?new=<用户 id>（.agents/rules/screens-admin-billing.md），弹窗里预选这个用户
// ============================================================================

async function openManual(page: Page, u: User): Promise<Locator> {
  await page.goto(`/#/billing/orders?new=${u.id}`)
  const dlg = page.getByRole('dialog', { name: '人工开单' })
  await expect(dlg).toBeVisible()
  await expect(dlg.getByText(u.email)).toBeVisible()
  return dlg
}

/** 先选套餐产品，再在周期下拉里选价格档 */
async function pickPrice(dlg: Locator, plan: string, amount: string): Promise<string> {
  await dlg.getByRole('combobox', { name: '套餐' }).click()
  await dlg.getByRole('option', { name: new RegExp(`(?:订阅|一次性)套餐 · ${plan}$`) }).click()
  await dlg.getByRole('combobox', { name: '计费周期' }).click()
  const option = dlg.getByRole('option', { name: new RegExp(`.*¥${amount.replace('.', '\\.')}$`) })
  const label = await text(option)
  await option.click()
  return label
}

/** 落点区（多项时是 fieldset，只有一项时是带名字的 group） */
const placement = (dlg: Locator) => dlg.getByRole('group', { name: /^这单落到哪一份/ })

test('C1：后台开单的落点', async ({ browser, world }) => {
  const { std, pro } = world.plans
  const u = await newUser('c1')
  await grant(u, std)
  const page = await openAdmin(browser)
  let dlg: Locator

  await step(page, 'C1', async () => {
    dlg = await openManual(page, u)
    const price = await pickPrice(dlg, std.name, '30.00')
    const place = placement(dlg)
    await expect(place).toContainText(`续一期：${std.name}`)
    // 同款只续不新开：服务端只给「续一期」一项时不让选、直接写结果；多项时它必须是默认选中的那项
    const renew = place.getByRole('radio', { name: new RegExp(`^续一期：${std.name}`) })
    const many = (await renew.count()) > 0
    if (many) await expect(renew).toBeChecked()
    await expect(dlg.getByRole('button', { name: '创建订单' })).toBeEnabled()
    return `选「${price}」：落点「${await text(place)}」，${many ? '默认选中续这一份' : '只有这一项，不让选、直接写结果'}；按钮「创建订单」可点`
  })

  await step(page, 'C1b', async () => {
    const price = await pickPrice(dlg, pro.name, '42.00')
    const place = placement(dlg)
    await expect(place.getByRole('radio', { name: new RegExp(`^换掉${std.name}，改成${pro.name}`) })).toBeVisible()
    await expect(place.getByRole('radio', { checked: true })).toHaveCount(0)
    const submit = dlg.getByRole('button', { name: '先选落点' })
    await expect(submit).toBeDisabled()
    await narrowShot(page, 'C1b-dialog')
    return `换选「${price}」：落点「${await text(place)}」一个都不选，按钮灰着「先选落点」`
  })

  await step(page, 'C1c', async () => {
    await placement(dlg).getByRole('radio', { name: new RegExp(`^换掉${std.name}，改成${pro.name}`) }).check()
    await dlg.getByRole('radio', { name: /^赠送（0 元）/ }).check()
    await dlg.getByLabel('开单原因（写入审计）').fill('w9browser 后台开单换套餐')
    await submit(page, dlg.getByRole('button', { name: '赠送开通' }))
    const toast = await seen(page, /已在原订阅上换套餐/)
    await expect(dlg).toBeHidden()
    const subs = await subscriptionsOf(u)
    expect(subs.map((s) => s.plan_id)).toEqual([pro.id])
    return `选「换掉${std.name}，改成${pro.name}」后按钮「赠送开通」；提示「${toast}」；用户名下只有一份，已是 ${pro.name}`
  })
})

test('C2：待支付低于最低额，改用赠送', async ({ browser, world }) => {
  const { mini } = world.plans
  const u = await newUser('c2')
  const page = await openAdmin(browser)
  let dlg: Locator

  await step(page, 'C2', async () => {
    dlg = await openManual(page, u)
    await pickPrice(dlg, mini.name, '0.50')
    await expect(dlg.getByRole('radio', { name: /^待用户支付/ })).toBeChecked()
    const warn = dlg.getByRole('alert').filter({ hasText: '低于支付渠道的最低付款额' })
    await expect(warn).toBeVisible()
    const said = await text(warn)
    expect(said).toContain('这单应付 ¥0.50，低于支付渠道的最低付款额 ¥1.00')
    await expect(warn.getByRole('button', { name: '改用赠送' })).toBeVisible()
    await expect(warn.getByRole('button', { name: '改用线下已收款' })).toBeVisible()
    await expect(dlg.getByRole('button', { name: '低于最低付款额' })).toBeDisabled()
    return `结算方式「待用户支付」时：「${said}」，按钮灰着「低于最低付款额」`
  })

  await step(page, 'C4b', async () => {
    await dlg.getByRole('button', { name: '改用赠送' }).click()
    await expect(dlg.getByRole('radio', { name: /^赠送（0 元）/ })).toBeChecked()
    await dlg.getByLabel('开单原因（写入审计）').fill('w9browser 后台赠送开通')
    await submit(page, dlg.getByRole('button', { name: '赠送开通' }))
    const toast = await seen(page, /已赠送开通，已新开一份订阅/)
    const customer = await openCustomer(browser, u)
    await expect(card(customer, mini.name)).toBeVisible()
    return `点「改用赠送」后结算方式变成赠送，「赠送开通」；提示「${toast}」；用户端我的套餐有${mini.name}`
  })
})

test('C3：后台待支付，用户在用户端付', async ({ browser, world }) => {
  const { std } = world.plans
  const u = await newUser('c3')
  const page = await openAdmin(browser)

  await step(page, 'C3', async () => {
    const dlg = await openManual(page, u)
    await pickPrice(dlg, std.name, '30.00')
    await expect(placement(dlg)).toContainText(`新开一份${std.name}`)
    await dlg.getByLabel('开单原因（写入审计）').fill('w9browser 后台待支付开单')
    await submit(page, dlg.getByRole('button', { name: '创建订单' }))
    const toast = await seen(page, /已创建，等待用户在 30 分钟内支付/)

    const customer = await openCustomer(browser, u)
    await go(customer, '/orders')
    const pending = customer.locator('section').filter({ hasText: '待支付' }).filter({ has: customer.getByRole('button', { name: '去支付' }) }).last()
    await expect(pending).toContainText('¥30.00')
    const row = await text(pending)
    await pending.getByRole('button', { name: '去支付' }).click()
    const modal = customer.getByRole('dialog')
    // 10-16 起付款方式是单选行，选好再点「去支付 ¥…」
    await modal.getByRole('radio', { name: /^支付宝/ }).click()
    await submit(customer, modal.getByRole('button', { name: /^去支付/ }))
    const paid = await payByCashier(modal, world, '30.00')
    await expect(modal.getByText(/已开通，有效期至/)).toBeVisible({ timeout: 20_000 })
    const ok = await text(modal.getByText(/已开通，有效期至/))
    await modal.getByRole('button', { name: '完成' }).click()
    await expect(card(customer, std.name)).toBeVisible()
    return `后台「${toast}」；用户端订单页「${row}」→ 去支付 → 支付宝；${paid}；弹窗「${ok}」；我的套餐有${std.name}`
  })
})

test('C4：后台线下已收款', async ({ browser, world }) => {
  const { basic } = world.plans
  const u = await newUser('c4')
  const page = await openAdmin(browser)

  await step(page, 'C4', async () => {
    const dlg = await openManual(page, u)
    await pickPrice(dlg, basic.name, '10.00')
    await dlg.getByRole('radio', { name: /^线下已收款/ }).check()
    await dlg.getByLabel('凭证号').fill(`W9B-OFFLINE-${u.id.slice(0, 6)}`)
    await dlg.getByLabel('开单原因（写入审计）').fill('w9browser 后台线下已收款')
    await submit(page, dlg.getByRole('button', { name: '入账并开通' }))
    const toast = await seen(page, /已按线下收款入账，已新开一份订阅/)
    const customer = await openCustomer(browser, u)
    await expect(card(customer, basic.name)).toBeVisible()
    return `填凭证号后「入账并开通」；提示「${toast}」；用户端我的套餐有${basic.name}`
  })
})

// ============================================================================
//  S1：运行时间距在刻度上（12-06）。源码守卫（tests/tokens.test.ts）只看写下来的值，拦不住组件默认值、
//  calc 与令牌叠出来的值、元素自带的浏览器默认边距（<p> 的 14px）；这里读浏览器算出的 padding / margin / gap，不在 {0,2,4,8,12,16,24,32} 上就红。
//  放行的只有几何尺寸：搜索框给放大镜留的 30、单位后缀按字数算出的右内距、仪表盘横轴与纵轴刻度对齐、
//  读屏专用元素的 -1px、用 1px gap 画的发丝分隔线（图表柱段），以及 auto 外边距算出来的剩余空间（> 32 或非整数的 margin）。
// ============================================================================
test('S1：后台运行时的间距都在刻度上', async ({ browser }) => {
  const page = await openAdmin(browser)
  const off: string[] = []
  for (const path of ['/#/dash', '/#/users/list', '/#/billing/orders', '/#/plans', '/#/nodes/nodes', '/#/servers', '/#/subscription', '/#/payment/providers', '/#/system/site', '/#/security/todo', '/#/security/todo/behavior', '/#/security/todo/cases', '/#/security/protect/sub', '/#/security/protect/site', '/#/security/protect/node', '/#/tickets']) {
    await page.goto(path)
    await expect(page.locator('main h1, main [role=log], main ul').first()).toBeVisible()
    await page.waitForLoadState('networkidle')
    const found = await page.evaluate(() => {
      const scale = new Set([0, 2, 4, 8, 12, 16, 24, 32])
      const props = ['paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft', 'marginTop', 'marginRight', 'marginBottom', 'marginLeft', 'rowGap', 'columnGap'] as const
      const geometric = (e: Element, p: string, n: number) =>
        (e.matches('input') && p === 'paddingLeft' && n === 30) ||
        (e.matches('input') && p === 'paddingRight' && e.parentElement?.querySelector('[id$="-unit"]') != null) ||
        (/(^|\s)_axis_/.test(e.className.toString()) && p === 'paddingLeft') ||
        (/srOnly/.test(e.className.toString()) && p.startsWith('margin')) ||
        ((p === 'rowGap' || p === 'columnGap') && n === 1)
      const out: string[] = []
      for (const root of [document.getElementById('admin-panel'), document.querySelector('aside, nav')]) {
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
            out.push(`${e.tagName.toLowerCase()}.${e.className.toString().split(' ')[0]} ${p}=${n}`)
          }
        }
      }
      return [...new Set(out)]
    })
    off.push(...found.map((f) => `${path} ${f}`))
  }
  expect(off, off.slice(0, 20).join('\n')).toEqual([])
})

// ============================================================================
//  L1：左缘一条线（12-06，screens-admin.md「左缘一条线」）。页标题、页签文字、筛选栏、表格首列文字
//  左缘相差不超过 2px；只看文字本身的位置，不看外框
// ============================================================================
test('L1：页标题、页签、筛选栏与表格首列对齐', async ({ browser }) => {
  const page = await openAdmin(browser)
  // 订阅下发 › 导入页（12-06）：说明与两张占比列表原来写死 16 内边距，比标题靠右 16；这里连同段落一起比
  for (const path of ['/#/billing/orders', '/#/nodes/pools', '/#/payment/providers', '/#/subscription/import']) {
    await page.goto(path)
    await expect(page.locator('main h1')).toBeVisible()
    // 真面板的种子数据里这几页不一定有行：没有行时只比页签
    await page.waitForLoadState('networkidle')
    const edges = await page.evaluate(() => {
      const main = document.querySelector('main')!
      const textLeft = (el: Element | null) => {
        if (!el) return null
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
        for (let n = walker.nextNode(); n; n = walker.nextNode()) {
          if (!n.textContent?.trim()) continue
          const range = document.createRange()
          range.selectNodeContents(n)
          const box = range.getBoundingClientRect()
          if (box.width > 0) return box.left
        }
        return null
      }
      return {
        title: textLeft(main.querySelector('h1')),
        tab: textLeft(main.querySelector('[role=tablist] [role=tab]')),
        cell: textLeft(main.querySelector('tbody td:not(:has(input[type=checkbox]))')),
        para: textLeft(main.querySelector('section p, [role=tabpanel] p, h1 ~ * p')),
      }
    })
    for (const [name, x] of Object.entries(edges)) {
      if (x != null) expect(Math.abs(x - edges.title!), `${path} ${name}`).toBeLessThanOrEqual(2)
    }
  }
})


// ============================================================================
//  L3：每一页标题离面板左边一样远（12-06，xiaobai「每个页面对于左侧边的间距不一样」）。
//  同一窗口宽度下逐页量页标题文字左缘到 <main> 左边的距离，全站只能有一个值；换几个常见宽度各量一遍。
//  无头 Chromium 默认藏滚动条，量不出「有滚动条的页往左偏半条滚动条」，所以这里自己起一个显示滚动条的浏览器；
//  高 1300 让一部分页面不满一屏、没有滚动条，两种页同台比较
// ============================================================================
test('L3：每一页标题离面板左边一样远', async ({ browserName }) => {
  test.skip(browserName !== 'chromium', '只在 Chromium 上能显示滚动条')
  const browser = await chromium.launch({ ignoreDefaultArgs: ['--hide-scrollbars'] })
  const page = await openAdmin(browser)
  const paths = ['/#/dash', '/#/users/list', '/#/tickets', '/#/plans', '/#/billing/orders', '/#/marketing/coupons', '/#/reseller/applications', '/#/nodes/nodes', '/#/servers', '/#/subscription', '/#/payment/providers', '/#/content/announce', '/#/system/site', '/#/security/todo']
  const bad: string[] = []
  const sizes: Array<[number, number]> = [[1280, 900], [1440, 900], [1920, 1300], [2560, 1440]]
  for (const [width, height] of sizes) {
    await page.setViewportSize({ width, height })
    const xs = new Map<string, number>()
    for (const path of paths) {
      await page.goto(path)
      await expect(page.locator('main h1')).toBeVisible()
      await page.waitForLoadState('networkidle')
      xs.set(
        path,
        await page.evaluate(() => {
          const main = document.querySelector('main')!
          const range = document.createRange()
          range.selectNodeContents(main.querySelector('h1')!)
          return Math.round((range.getBoundingClientRect().left - main.getBoundingClientRect().left) * 10) / 10
        }),
      )
    }
    const values = [...new Set(xs.values())]
    if (values.length > 1) bad.push(`${width}×${height}: ${[...xs].map(([p, x]) => `${p}=${x}`).join(' ')}`)
  }
  await browser.close()
  expect(bad, bad.join('\n')).toEqual([])
})

// ============================================================================
//  W1：短值单元格不折行（12-06，xiaobai：优惠券「0 / 不限」「至 10-21」「20% 折扣」被长长的「适用套餐」挤成两行）。
//  逐页扫表格里 ≤14 字的文字片段（数字、日期、状态、比例），在 1280 宽下不能折成两行；长文本列（列的 fill）不算。
//  种子里不一定有长套餐名，优惠券页先把接口回的适用套餐换成一长串，再看短值列
// ============================================================================
test('W1：表格里的短值不折行', async ({ browser }) => {
  const page = await openAdmin(browser)
  await page.route(/\/v1\/plans(\?.*)?$/, async (route) => {
    const res = await route.fetch()
    const body = await res.json()
    const tpl = body.plans[0]
    if (tpl) body.plans = Array.from({ length: 6 }, (_, i) => ({ ...tpl, id: `00000000-0000-4000-8000-00000000000${i}`, name: `不限时${(i + 1) * 150}G-企业专线套餐（不可叠加流量）` }))
    await route.fulfill({ response: res, json: body })
  })
  await page.route(/\/v1\/coupons(\?.*)?$/, async (route) => {
    if (route.request().method() !== 'GET') return route.continue()
    const res = await route.fetch()
    const body = await res.json()
    body.coupons = body.coupons.map((c: Record<string, unknown>) => ({ ...c, max_redemptions: null, applicable_plan_ids: Array.from({ length: 6 }, (_, i) => `00000000-0000-4000-8000-00000000000${i}`) }))
    await route.fulfill({ response: res, json: body })
  })
  const bad: string[] = []
  for (const path of ['/#/marketing/coupons', '/#/users/list', '/#/billing/orders', '/#/plans', '/#/nodes/nodes', '/#/nodes/pools', '/#/payment/providers', '/#/reseller/applications', '/#/content/announce', '/#/security/todo/behavior']) {
    await page.goto(path)
    await expect(page.locator('main h1')).toBeVisible()
    await page.waitForLoadState('networkidle')
    const found = await page.evaluate(() => {
      const out: string[] = []
      for (const td of document.querySelectorAll('main tbody td')) {
        if (td.querySelector(':scope > span[class*="fillText"]')) continue
        const walker = document.createTreeWalker(td, NodeFilter.SHOW_TEXT)
        for (let t = walker.nextNode(); t; t = walker.nextNode()) {
          const s = t.textContent?.trim() ?? ''
          if (!s || s.length > 14) continue
          const range = document.createRange()
          range.selectNodeContents(t)
          const lines = new Set([...range.getClientRects()].filter((b) => b.width > 0).map((b) => Math.round(b.top))).size
          if (lines > 1) out.push(`「${s}」折成 ${lines} 行`)
        }
      }
      return [...new Set(out)]
    })
    bad.push(...found.map((f) => `${path} ${f}`))
  }
  expect(bad, bad.slice(0, 20).join('\n')).toEqual([])
})

// ============================================================================
//  L4：「输入框 + 按钮」一组底边对齐、同高、紧贴（12-06，链式组「加入落地节点」原来按钮矮 4px、高出 31px）。
//  逐页找 .field-action，比较里面输入控件与按钮的下缘、高度、间距。种子里不一定有链式组，链式组页先注入一个
// ============================================================================
test('L4：输入框与按钮一组底边对齐、同高', async ({ browser }) => {
  const page = await openAdmin(browser)
  await page.route(/\/v1\/chain-groups(\?.*)?$/, async (route) => {
    if (route.request().method() !== 'GET') return route.continue()
    const now = new Date().toISOString()
    const member = (code: number, i: number) => ({ id: `m${code}`, code, landing_node_id: 'x', link_node_id: null, link_port: null, name: null, traffic_rate_factor: 1, enabled: true, sort_order: i, route_group_id: null, route_rules_off: [], row_version: 1 })
    await route.fulfill({ json: { groups: [{ id: 'g1', name: '入口', entry_node_id: 'x', link_protocol: 'ss2022', enabled: true, route_enabled: false, route_note: '', route_exits: [], row_version: 1, members: [6, 7].map(member), created_at: now, updated_at: now }] } })
  })
  const bad: string[] = []
  let seen = 0
  for (const path of ['/#/nodes/chain']) {
    await page.goto(path)
    await page.reload()
    await expect(page.locator('main .field-action').first()).toBeVisible()
    const groups = await page.evaluate(() =>
      [...document.querySelectorAll('main .field-action')].map((g) => {
        const control = g.querySelector('input, select, button[role=combobox], [role=combobox], textarea')!.getBoundingClientRect()
        const button = [...g.querySelectorAll('button')].filter((b) => b.getAttribute('role') !== 'combobox').pop()!.getBoundingClientRect()
        return { bottom: button.bottom - control.bottom, height: button.height - control.height, gap: button.left - control.right }
      }),
    )
    seen += groups.length
    groups.forEach((g, i) => {
      if (Math.abs(g.bottom) > 1 || Math.abs(g.height) > 1 || g.gap > 9) bad.push(`${path} 第 ${i + 1} 组：下缘差 ${g.bottom}，高度差 ${g.height}，间距 ${g.gap}`)
    })
  }
  expect(seen).toBeGreaterThan(0)
  expect(bad, bad.join('\n')).toEqual([])
})
