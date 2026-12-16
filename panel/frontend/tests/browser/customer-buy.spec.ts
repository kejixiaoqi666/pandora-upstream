import type { Request } from '@playwright/test'
import { registerBuyer, verifyPurchase } from './purchase.ts'
import { expireOrderSql, newUser, setBalance, sql } from './api.ts'
import { appArticles, backToSubs, card, expect, go, openCard, happened, monthsLater, nav, narrowShot, openCustomer, payByCashier, planCard, step, tailOf, test, text, submit } from './fixtures.ts'

// ============================================================================
//  用户端 A 组（A0–A4）：新购走渠道付、另买一份（不起名被拦、同款提示续费、起名）、
//  续费余额够。一个用户从头走到尾，和真人一样一步接一步（10-16 起没有流量包，一次性套餐见 customer-once.spec.ts）
// ============================================================================

test('A：新购、另买一份、续费', async ({ browser, world }) => {
  const { std } = world.plans
  const { page, u } = await registerBuyer(browser)

  await step(page, 'A1', async () => {
    await nav(page, '选购')
    await planCard(page, std.name).getByRole('link', { name: `购买${std.name}`, exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name: `买${std.name}` })).toBeVisible()
    await expect(page.getByRole('radio', { name: /^1 个月/ })).toHaveAttribute('aria-checked', 'true')
    await expect(page.getByText('要付 ¥30.00', { exact: true })).toBeVisible()
    await narrowShot(page, 'A1-confirm')
    // 下了单确认页就不再报价：再报只会撞上刚下的这张单（409 order_pending，生产上每天十几条）
    let requoted = 0
    const onRequest = (r: Request) => {
      if (r.method() === 'POST' && r.url().includes('/v1/me/checkout/quote')) requoted++
    }
    page.on('request', onRequest)
    const payment = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/pay'))
    await submit(page, page.getByRole('button', { name: `买${std.name}，付 ¥30.00` }))
    await expect(page).toHaveURL(/#\/checkout\/pay\//)
    expect(new URLSearchParams(page.url().split('?')[1]).get('expected_total')).toBe('3000')
    expect((await payment).postDataJSON()).toMatchObject({ expected_total: 3000 })
    page.off('request', onRequest)
    expect(requoted, '下单后确认页又报了价').toBe(0)
    await expect(page.getByText('¥30.00', { exact: true })).toBeVisible()
    await narrowShot(page, 'A1-pay')
    const order = page.url().split('#/checkout/pay/')[1]!.split('?')[0]!
    const paid = await payByCashier(page, world, '30.00')
    await expect(page.getByRole('heading', { name: '新的一份买好了' })).toBeVisible({ timeout: 20_000 })
    const doneTail = await tailOf(page.getByRole('main'))
    await page.getByRole('main').getByRole('button', { name: '复制', exact: true }).click()
    await expect(page.getByText(/^已复制「/).first()).toBeVisible()
    const copied = await page.evaluate(() => navigator.clipboard.readText())
    const lines = await happened(page)
    await narrowShot(page, 'A1-done')
    await backToSubs(page)
    const subTail = await tailOf(card(page, std.name))
    expect(subTail === doneTail && copied.endsWith(doneTail), '复制、新链接与我的套餐尾号一致').toBe(true)
    await verifyPurchase(order, u.id, std.id, copied)
    return `页面注册；确认页「要付 ¥30.00」、下单后没有再报价、付款页 ¥30.00；${paid}；完成页「新的一份买好了」「${lines[0]}」；尾号一致，同单入账一次、权益一份，复制链接拉取与节点凭据核对通过`
  })

  await step(page, 'A2', async () => {
    await page.getByRole('link', { name: /再买一份，分开用/ }).click()
    await expect(page.getByRole('heading', { level: 1, name: '再买一份' })).toBeVisible()
    await planCard(page, std.name).getByRole('link', { name: '购买', exact: true }).click()
    // 名下已有一份同款：默认「套餐名 2」，选填；清空了提交时仍用它，按钮不灰
    const name = page.getByLabel(/给它起个名字/)
    await expect(name).toHaveValue(`${std.name} 2`)
    await name.fill('')
    const shown = page.getByText(`App 里会显示成「${std.name} 2」`)
    await expect(shown).toBeVisible()
    await expect(page.getByRole('button', { name: '买一份新的，付 ¥30.00' })).toBeEnabled()
    return `名字默认「${std.name} 2」；清空后「${await text(shown)}」，按钮照常可点`
  })

  await step(page, 'A2b', async () => {
    const tip = page.getByText(`你已经有一份${std.name}`)
    await expect(tip).toBeVisible()
    const seen = await text(tip)
    await page.getByRole('link', { name: '只想延长它？改成续费 →' }).click()
    await expect(page.getByRole('heading', { level: 1, name: '续费' })).toBeVisible()
    await page.goBack()
    await expect(page.getByRole('heading', { level: 1, name: '再买一份' })).toBeVisible()
    return `「${seen}」；点「只想延长它？改成续费 →」到了续费确认页`
  })

  await step(page, 'A3', async () => {
    await page.getByLabel(/给它起个名字/).fill('妈妈的')
    const shown = page.getByText(/App 里会显示成「妈妈的」/)
    const shownText = await text(shown)
    await submit(page, page.getByRole('button', { name: '买一份新的，付 ¥30.00' }))
    await expect(page).toHaveURL(/#\/checkout\/pay\//)
    const paid = await payByCashier(page, world, '30.00')
    await expect(page.getByRole('heading', { name: '新的一份买好了' })).toBeVisible({ timeout: 20_000 })
    const lines = await happened(page)
    expect(lines[0]).toContain(`妈妈的 · ${std.name}`)
    await backToSubs(page)
    // 两份：顶部切换条各一个，同一时间只显示选中的那份
    await expect(appArticles(page)).toHaveCount(2)
    await expect(page.getByRole('tablist', { name: '你的几份' }).getByRole('tab')).toHaveCount(2)
    await openCard(page, '妈妈的')
    await expect(card(page, std.name)).toBeHidden()
    await openCard(page, std.name)
    await expect(card(page, '妈妈的')).toBeHidden()
    return `「${shownText}」；${paid}；完成页「${lines[0]}」；我的套餐两份「${std.name}」「妈妈的」，切换条点哪份显示哪份`
  })

  await step(page, 'A4', async () => {
    await setBalance(u, 5000, 'A4 续费余额够')
    await page.reload()
    await (await openCard(page, std.name)).getByRole('link', { name: /^续费/ }).click()
    await expect(page.getByRole('heading', { level: 1, name: '续费' })).toBeVisible()
    const callout = await text(page.getByText(/^到期日 .+ → .+。链接不变/))
    const [, from = '', to = ''] = /到期日 (.+?) → (.+?)。/.exec(callout) ?? []
    expect(monthsLater(from, to, 1), `到期日 ${from} → ${to} 是一个月`).toBe(true)
    await expect(page.getByText('余额够付，¥30.00 全部用余额')).toBeVisible()
    await narrowShot(page, 'A4-confirm')
    await submit(page, page.getByRole('button', { name: '续费，用余额付 ¥30.00' }))
    await expect(page.getByRole('heading', { name: '续费好了' })).toBeVisible({ timeout: 20_000 })
    // 余额读数在下单后才重新拉取：等页面写出扣过之后的余额再读；全用余额付，没有「在线付了」
    await expect(page.getByText(/^余额付了 ¥30\.00；余额还剩 ¥20\.00$/)).toBeVisible()
    // 到期日会自动重试：页面先渲染、数据随后到齐时不读早
    await expect(page.getByRole('heading', { name: '发生了什么' }).locator('xpath=following-sibling::ul[1]').getByRole('listitem').first()).toContainText(`用到 ${to}（原来 ${from}）`)
    const lines = await happened(page)
    return `确认页「${callout}」「余额够付，¥30.00 全部用余额」；完成页「${lines[0]}」「${lines[1]}」`
  })
})

// ----------------------------------------------------------------------------
//  A0：同款已有待付款单时再买。先下一张停在付款页不付，再从选购页买同一款
// ----------------------------------------------------------------------------

/** 下一张 W9 标准的新购单、停在付款页，返回订单 id */
async function leavePending(page: import('@playwright/test').Page, planId: string, button: string): Promise<string> {
  await go(page, `/checkout?new=${planId}`)
  await submit(page, page.getByRole('button', { name: button }))
  await expect(page).toHaveURL(/#\/checkout\/pay\//)
  const id = /#\/checkout\/pay\/([^?]+)/.exec(page.url())?.[1] ?? ''
  // 换一个页面实例再来：页面内存里记着刚下的单会直接重开它的付款，这里要看的是服务端拦下第二张
  await page.reload()
  return decodeURIComponent(id)
}

/** 报价通过时下单按钮会出来，点一下由建单拦下；报价就被拦时页面直接给提示，不点 */
async function clickBuyIfQuoted(page: import('@playwright/test').Page, button: string): Promise<void> {
  const buy = page.getByRole('button', { name: button })
  await expect(buy.or(page.getByText(/还没付款|超过付款期限/)).first()).toBeVisible()
  if (await buy.isVisible()) await submit(page, buy)
}

/** 确认页上关于那张待付款单的提示：取页面上实际出现的那句（拦在建单时是提示框，拦在报价时是加载失败） */
async function pendingNotice(page: import('@playwright/test').Page): Promise<string> {
  const notice = page.getByText(/还没付款|超过付款期限/).first()
  await expect(notice).toBeVisible()
  return text(notice.locator('xpath=..'))
}

// 报价接口在报价阶段就回 409 order_pending：确认页按码给「取消它 / 去付款」，不当加载失败
test('A0：同款已有待付款单', async ({ browser, world }) => {
  const { std } = world.plans
  const page = await openCustomer(browser, await newUser('a0'))

  await step(page, 'A0', async () => {
    await leavePending(page, std.id, `买${std.name}，付 ¥30.00`)
    await nav(page, '选购')
    await planCard(page, std.name).getByRole('link', { name: `购买${std.name}`, exact: true }).click()
    await clickBuyIfQuoted(page, `买${std.name}，付 ¥30.00`)
    const seen = await pendingNotice(page)
    await expect(page.getByRole('button', { name: '取消它' }), `页面上看到的：${seen}`).toBeVisible()
    await expect(page.getByRole('link', { name: '去付款' })).toBeVisible()
    await submit(page, page.getByRole('button', { name: '取消它' }))
    await expect(page.getByText('那张单已取消，没有扣钱。现在可以重新下单了')).toBeVisible()
    return `「${seen}」；给「取消它」「去付款」；取消后提示可以重新下单`
  })
})

test('A0b：那张待付款单已超过付款期限', async ({ browser, world }) => {
  const { std } = world.plans
  const page = await openCustomer(browser, await newUser('a0b'))

  await step(page, 'A0b', async () => {
    const orderId = await leavePending(page, std.id, `买${std.name}，付 ¥30.00`)
    // SQL 夹具（时间流逝）：把这张单的付款期限拨到一分钟前，订单仍是待支付——与 C5 同一做法。
    // 只改 orders.expires_at，不动预留：释放任务按预留的到期找单，不会在测试中途把它关掉
    sql('付款期限拨到过去', expireOrderSql(orderId))
    await nav(page, '选购')
    await planCard(page, std.name).getByRole('link', { name: `购买${std.name}`, exact: true }).click()
    await clickBuyIfQuoted(page, `买${std.name}，付 ¥30.00`)
    const seen = await pendingNotice(page)
    await expect(page.getByRole('button', { name: '取消它' }), `页面上看到的：${seen}`).toBeVisible()
    await expect(page.getByRole('link', { name: '去付款' })).toHaveCount(0)
    return `「${seen}」；只给「取消它」，没有「去付款」`
  })
})
