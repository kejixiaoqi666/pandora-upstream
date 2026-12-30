import type { Locator, Page } from '@playwright/test'
import { expireOrderSql, grant, newUser, sql } from './api.ts'
import { backToSubs, card, expect, happened, isWriteResponse, openCard, nav, narrowShot, openCustomer, payByCashier, planCard, seen, step, tailOf, test, text, submit } from './fixtures.ts'

/**
 * 长按确认（ui/HoldButton，design-spec-customer 第 9 节）：按住直到这次写请求的响应回来再松开。
 * 与 fixtures 的 submit 同一口径，只认按下之后发出的第一个写请求
 */
async function hold(page: Page, target: Locator): Promise<void> {
  const done = page.waitForResponse(isWriteResponse, { timeout: 20_000 })
  await target.hover()
  await page.mouse.down()
  await done
  await page.mouse.up()
}

// ============================================================================
//  用户端 C5（超时单）与 C8（改名、按份换新链接、完成页的 App 更新说明）
// ============================================================================

test('C5：超时单', async ({ browser, world }) => {
  const { basic } = world.plans
  const page = await openCustomer(browser, await newUser('c5'))

  await step(page, 'C5', async () => {
    await nav(page, '选购')
    await planCard(page, basic.name).getByRole('link', { name: `购买${basic.name}`, exact: true }).click()
    await submit(page, page.getByRole('button', { name: `买${basic.name}，付 ¥10.00` }))
    await expect(page).toHaveURL(/#\/checkout\/pay\//)
    await expect(page.getByRole('link', { name: /在这台电脑上打开收银台/ })).toBeVisible()
    const orderId = decodeURIComponent(/#\/checkout\/pay\/([^?]+)/.exec(page.url())?.[1] ?? '')
    // SQL 夹具（时间流逝）：付款期限拨到一分钟前，订单仍是待支付（与 C5 同一做法）。
    // 只改 orders.expires_at、不动预留：释放任务按预留的到期找单，不会在测试中途把它关掉
    sql('付款期限拨到过去', expireOrderSql(orderId))
    await page.reload()
    const title = await seen(page, '这张单已超过付款期限')
    const how = await seen(page, '取消它（不会扣钱），再重新下单就行。')
    await expect(page.getByRole('button', { name: '取消这张单，重新下单' })).toBeVisible()
    await expect(page.getByRole('link', { name: /在这台电脑上打开收银台/ })).toHaveCount(0)
    await narrowShot(page, 'C5-lapsed')
    return `付款页「${title}」「${how}」，只给「取消这张单，重新下单」`
  })

  await step(page, 'C5b', async () => {
    await submit(page, page.getByRole('button', { name: '取消这张单，重新下单' }))
    await expect(page).toHaveURL(/#\/plans/)
    await planCard(page, basic.name).getByRole('link', { name: `购买${basic.name}`, exact: true }).click()
    await submit(page, page.getByRole('button', { name: `买${basic.name}，付 ¥10.00` }))
    const paid = await payByCashier(page, world, '10.00')
    await expect(page.getByRole('heading', { name: '新的一份买好了' })).toBeVisible({ timeout: 20_000 })
    const lines = await happened(page)
    return `取消后回到选购页；重下的单 ${paid}；完成页「${lines[0]}」`
  })
})

test('C8：改名与按份换新链接', async ({ browser, world }) => {
  const { std, basic } = world.plans
  const u = await newUser('c8')
  await grant(u, std)
  await grant(u, basic)
  const page = await openCustomer(browser, u)
  const naming = page.getByRole('dialog', { name: '起名字' })
  const rotate = page.getByRole('dialog', { name: '换一个新链接？' })

  await step(page, 'C8', async () => {
    // 两份都没起名：切换条点到基础版，主卡上有「起个名字，好分清是谁的」+「起名字」
    await (await openCard(page, basic.name)).getByRole('button', { name: '起名字', exact: true }).click()
    await naming.getByLabel('名字', { exact: true }).fill('妈妈的')
    await submit(page, naming.getByRole('button', { name: '保存' }))
    const toast = await seen(page, /已保存名字，App 里更新一次后显示「妈妈的」/)
    await expect(card(page, '妈妈的')).toBeVisible()
    await (await openCard(page, std.name)).getByRole('button', { name: '起名字', exact: true }).click()
    await naming.getByLabel('名字', { exact: true }).fill('妈妈的')
    await submit(page, naming.getByRole('button', { name: '保存' }))
    const err = naming.getByText(`这个名字已经用在「妈妈的 · ${basic.name}」上了，换一个吧`)
    await expect(err).toBeVisible()
    const why = await text(err)
    await narrowShot(page, 'C8-taken')
    await naming.getByLabel('名字', { exact: true }).fill('我的手机')
    await submit(page, naming.getByRole('button', { name: '保存' }))
    await expect(card(page, '我的手机')).toBeVisible()
    return `给基础版起名「妈妈的」：「${toast}」；标准版也叫「妈妈的」时输入框下「${why}」；改叫「我的手机」成功`
  })

  await step(page, 'C8d', async () => {
    const tabs = page.getByRole('tablist', { name: '你的几份' }).getByRole('tab')
    const names = async () => (await tabs.allInnerTexts()).map((t) => t.split('\n')[0]!.trim())
    const before = await names()
    const last = before.at(-1)!
    await submit(page, (await openCard(page, last)).getByRole('button', { name: /^排到最前/ }))
    await expect(page.getByText(`「${last}」排到第 1 个`)).toBeVisible()
    await page.reload()
    await expect(tabs.first()).toHaveText(new RegExp(`^${last}`))
    return `「${before.join('、')}」里把「${last}」排到最前，刷新后是「${(await names()).join('、')}」`
  })

  await step(page, 'C8b', async () => {
    const before = await tailOf(await openCard(page, '我的手机'))
    await card(page, '我的手机').getByRole('button', { name: /^换新链接/ }).click()
    const warn = await text(rotate.getByText(/旧链接马上失效/))
    await hold(page, rotate.getByRole('button', { name: '按住换新链接' }))
    await expect(page.getByRole('heading', { name: '已换新链接' })).toBeVisible()
    // 链接列表换好后重新拉取：等新链接的尾号出来再读
    await expect(page.getByRole('main').getByText(/^····\S{4}$/).first(), '换了新链接，尾号要变').not.toHaveText(`····${before}`)
    const after = await tailOf(page.getByRole('main'))
    const lines = await happened(page)
    await narrowShot(page, 'C8b-rotated')
    await backToSubs(page)
    await (await openCard(page, '我的手机')).getByRole('button', { name: /^换新链接/ }).click()
    await hold(page, rotate.getByRole('button', { name: '按住换新链接' }))
    const wait = rotate.getByRole('button', { name: /^刚换过，\d+ 分钟后才能再换$/ })
    await expect(wait).toBeDisabled()
    const waitText = await text(wait)
    await rotate.getByRole('button', { name: '不换了' }).click()
    const momBefore = await tailOf(await openCard(page, '妈妈的'))
    await card(page, '妈妈的').getByRole('button', { name: /^换新链接/ }).click()
    await hold(page, rotate.getByRole('button', { name: '按住换新链接' }))
    await expect(page.getByRole('heading', { name: '已换新链接' })).toBeVisible()
    await expect(page.getByRole('main').getByText(/^····\S{4}$/).first()).not.toHaveText(`····${momBefore}`)
    const momAfter = await tailOf(page.getByRole('main'))
    return `弹层「${warn}」；换好后「${lines[0]}」，····${before} → ····${after}；马上再换按钮灰着「${waitText}」；另一份 ····${momBefore} → ····${momAfter}`
  })

  await step(page, 'C8c', async () => {
    await page.getByRole('link', { name: '不知道点哪？看看你的 App 在哪点更新 ›' }).click()
    await expect(page).toHaveURL(/#\/help\?update=/)
    await expect(page.getByRole('heading', { name: '在 App 里点一次「更新」' })).toBeVisible()
    const device = await text(page.getByRole('radiogroup', { name: '你的设备' }).getByRole('radio', { checked: true }))
    // 一次只看一个 App：先在「你用的 App」里选，下面只有它的三步
    const chooser = page.getByRole('radiogroup', { name: '你用的 App' })
    const apps = (await chooser.getByRole('radio').allInnerTexts()).map((s) => s.trim())
    expect(apps.length, '这台设备至少有一个 App 的说明').toBeGreaterThan(0)
    await expect(page.getByRole('article').getByRole('heading', { level: 3 })).toHaveText([apps[0]!])
    // 引用 App 自己的按钮名（用户 10-08 定的例外）：照它的中文界面写、按钮样式，第一次出现补半句说明
    await page.getByRole('radiogroup', { name: '你的设备' }).getByRole('radio', { name: '安卓手机' }).click()
    await chooser.getByRole('radio', { name: 'v2rayNG' }).click()
    const v2rayNG = page.getByRole('article').locator('section').filter({ has: page.getByRole('heading', { name: 'v2rayNG', exact: true }) })
    await expect(v2rayNG.getByText('更新订阅', { exact: true })).toBeVisible()
    const tap = await text(v2rayNG.getByRole('listitem').nth(1))
    expect(tap).toContain('更新订阅（就是更新你添加的那条链接）')
    return `换新链接完成页的链接打开帮助中心「在 App 里点一次「更新」」，设备选中「${device}」，有 ${apps.join('、')} 的三步说明；Android 下 v2rayNG 写「${tap}」`
  })

  await step(
    page,
    'C8e',
    async () => {
      // 内置的更新指南与教程和后台文章一起参与搜索：目录里列出来的才算命中，右边放的是目录第一条
      await page.goto('/#/help')
      const search = page.getByRole('searchbox', { name: '搜索帮助文章' })
      const toc = page.getByRole('navigation', { name: '帮助文章' })
      const guideRow = toc.getByRole('link', { name: '节点不对？在 App 里更新' })
      const tutorialRows = toc.getByRole('link', { name: /^(安卓 · FlClash|电脑 · Clash Verge Rev|苹果 · 星拓 Nextin)$/ })
      const heading = page.getByRole('article').getByRole('heading', { level: 2 })
      // 先点开一篇教程，再改搜索词：右边跟着新的命中走，不钉在先前那篇上
      await toc.getByRole('link', { name: '安卓 · FlClash' }).click()
      await expect(heading).toHaveText('FlClash 使用教程')
      await search.fill('更新')
      await expect(heading).toHaveText('在 App 里点一次「更新」')
      await expect(tutorialRows).toHaveCount(0)
      await search.fill('flclash')
      await expect(tutorialRows).toHaveText(['安卓 · FlClash'])
      await expect(guideRow).toHaveCount(0)
      await expect(toc.getByText('没有找到相关文章')).toHaveCount(0)
      const shown = await text(heading)
      expect(shown).toBe('FlClash 使用教程')
      await search.fill('这个词哪篇都没有')
      await expect(toc.getByText('没有找到相关文章')).toBeVisible()
      await expect(tutorialRows).toHaveCount(0)
      await expect(page.getByRole('article')).toHaveCount(0)
      await search.fill('')
      await expect(guideRow).toBeVisible()
      await expect(tutorialRows).toHaveCount(3)
      await expect(toc.getByText(/没有找到相关文章|暂时没有文章/)).toHaveCount(0)
      return `点开 FlClash 后搜「更新」右边换成更新指南；搜「flclash」目录只剩「安卓 · FlClash」、右边「${shown}」；搜不存在的词才写「没有找到相关文章」；清空后置顶一行与三篇教程都回来`
    },
    { narrow: true },
  )
})
