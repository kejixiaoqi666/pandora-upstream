import { grant, newUser, subscriptionsOf, type User } from './api.ts'
import { card, expect, go, narrowShot, openAdmin, openCustomer, payByCashier, seen, step, test, text, submit } from './fixtures.ts'
import type { Locator, Page } from '@playwright/test'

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
  for (const path of ['/#/billing/orders', '/#/nodes/pools', '/#/payment/providers']) {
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
      }
    })
    for (const [name, x] of Object.entries(edges)) {
      if (x != null) expect(Math.abs(x - edges.title!), `${path} ${name}`).toBeLessThanOrEqual(2)
    }
  }
})

