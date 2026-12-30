import { expect, type Page } from '@playwright/test'
import { baseURL } from './env.ts'
import { openApp, openState, openStates, visit } from './pages.ts'
import { test } from './test.ts'

// 操作之后不挪位（.agents/rules/design-spec.md 第 16 节）：量被点元素和旁边内容的位移，用真实鼠标点

test.describe.configure({ mode: 'parallel' })

// 报错挤进来、主按钮跑到手指外面，是 xiaobai 12-24 点名要查的。每个字段下面固定占一行，报错写在那一行里（customer/auth-ui.tsx 的 LINE）
test('customer：登录空提交报错时，登录按钮不挪位', async ({ browser }) => {
  const context = await browser.newContext({ baseURL: baseURL('customer'), viewport: { width: 375, height: 812 }, reducedMotion: 'reduce' })
  const page = await context.newPage()
  await page.goto('/#/login')
  const submit = page.locator('form button[type=submit]')
  // 登录公告、标语晚到，等页面静下来再量
  await expect(page.getByText('公告', { exact: true })).toBeVisible()
  await page.waitForLoadState('networkidle')
  const before = (await submit.boundingBox())!
  await submit.click()
  await expect(page.getByText('请输入密码')).toBeVisible()
  const after = (await submit.boundingBox())!
  expect(Math.abs(after.y - before.y), '报错把登录按钮推走了').toBeLessThan(1)
  await context.close()
})

// 勾选后批量条浮在面板底部、筛选条留在原处：被勾的那一行不能挪位，否则下一次点击就点到别的行。
// 12-24 之前批量条顶替筛选条，两条不一样高，表格上下跳 12 到 131px；服务器页的「N 台可升级」勾选时收起，上跳 75px
test('admin：勾选一行后列表不挪位，多勾一行批量条不横移（用户、节点、服务器、优惠券、提现、待处理到账、公告、知识库，1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/users/list', width: 1280 })
  for (const width of [1280, 375]) {
    for (const path of ['/users/list', '/nodes/nodes', '/servers', '/marketing/coupons', '/payment/withdraw', '/billing/arrears', '/content/announce', '/content/kb']) {
      await visit(page, { path, width })
      // 第一行的勾选框（跳过表头的全选）；量它外面那层的位置，输入框本身是藏起来的
      const top = (nth = 0) =>
        page.evaluate((nth) => {
          const box = [...document.querySelectorAll<HTMLInputElement>('main input[type="checkbox"]:not([role="switch"]):not(:disabled)')].filter((el) => !/全选|全部/.test(el.getAttribute('aria-label') ?? ''))[nth]
          const r = box?.parentElement?.getBoundingClientRect()
          return r ? { x: r.x + r.width / 2, y: r.y + r.height / 2 } : null
        }, nth)
      const before = await top()
      expect(before, `${path} 有可勾选的行`).not.toBeNull()
      // 用真实的鼠标点：locator.click 会先把元素滚进视野，量出来的位移里混着它的滚动
      await page.mouse.click(before!.x, before!.y)
      await expect(page.getByRole('toolbar', { name: '批量操作' })).toBeVisible()
      const after = await top()
      expect(Math.abs(after!.y - before!.y), `${path} @${width} 勾选后这一行的纵向位移`).toBeLessThan(1)
      // 再勾一行：「已选 1」变「已选 2」，居中的批量条不能跟着横移，手正要点的批量按钮会挪走（12-25 量到 1px：数字不等宽）
      const second = await top(1)
      if (second) {
        const clear = page.getByRole('button', { name: '取消选择' })
        const x = (await clear.boundingBox())!.x
        await page.mouse.click(second.x, second.y)
        await expect(page.getByRole('toolbar', { name: '批量操作' })).toContainText('已选 2')
        expect(Math.abs((await clear.boundingBox())!.x - x), `${path} @${width} 多勾一行后批量条的横向位移`).toBeLessThan(0.5)
      }
      await page.getByRole('button', { name: '取消选择' }).click()
      await expect(page.getByRole('toolbar', { name: '批量操作' })).toHaveCount(0)
    }
  }
})

// 后台整页不滚，只有内容面板滚（admin/Shell.module.css）。面板里找不到定位祖先的绝对定位元素（读屏隐藏文字）曾按整页排、
// 把文档撑高 300 到 470px，鼠标在侧栏上滚轮就带着整页连侧栏一起滚（12-28 录屏）
test('admin：鼠标在侧栏上滚轮，整页与侧栏不动（仪表盘、用户、节点，1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/dash', width: 1280 })
  for (const path of ['/dash', '/users/list', '/nodes/nodes']) {
    await visit(page, { path, width: 1280 })
    await page.mouse.move(110, 400)
    for (let i = 0; i < 3; i++) await page.mouse.wheel(0, 400)
    await page.waitForTimeout(200)
    const moved = await page.evaluate(() => ({ page: window.scrollY, side: document.getElementById('admin-sidebar')!.getBoundingClientRect().top }))
    expect(moved, `${path} 在侧栏上滚轮后`).toEqual({ page: 0, side: 0 })
  }
  await page.context().close()
})

// 浮层（components/ui/popover）靠 transform 定位，里面 position: fixed 的下拉列表曾改按浮层算坐标，飞出屏幕、把页面带出横向滚动（12-25）
test('admin：「筛选」浮层里打开下拉，列表贴着下拉框、不出屏，滚动页面就收起（订单页，1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/billing/orders', width: 1280 })
  for (const width of [1280, 375]) {
    await visit(page, { path: '/billing/orders', width })
    await page.getByRole('button', { name: /^筛选/ }).click()
    const select = page.getByRole('dialog', { name: '筛选' }).getByRole('combobox', { name: '订单类型' })
    await select.click()
    const list = (await page.getByRole('listbox').boundingBox())!
    const box = (await select.boundingBox())!
    expect(list.x, `@${width} 列表左边`).toBeGreaterThanOrEqual(0)
    expect(list.x + list.width, `@${width} 列表右边`).toBeLessThanOrEqual(width)
    const gap = list.y - (box.y + box.height)
    expect(gap, `@${width} 列表顶边在下拉框底边下面`).toBeGreaterThanOrEqual(0)
    expect(gap, `@${width} 列表贴着下拉框`).toBeLessThanOrEqual(8)
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `@${width} 横向滚动`).toBeLessThanOrEqual(0)
    // 页面一滚，浮层跟着按钮走，列表当场收起，不留在原地
    await page.mouse.move(width / 2, 700)
    await page.mouse.wheel(0, 60)
    await expect(page.getByRole('listbox'), `@${width} 滚动后列表收起`).toHaveCount(0)
    await page.keyboard.press('Escape')
    await expect(page.getByRole('dialog', { name: '筛选' })).toHaveCount(0)
  }
})

// 点外面是想收起浮层：那一下不能顺带打开底下那张订单，也不能切页签；下一下照常
test('admin：「筛选」浮层开着点表格行，只收浮层、不打开订单（1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/billing/orders', width: 1280 })
  const popover = page.getByRole('dialog', { name: '筛选' })
  for (const width of [1280, 375]) {
    await visit(page, { path: '/billing/orders', width })
    const row = page.getByRole('row').nth(5)
    const r = (await row.boundingBox())!
    const clickRow = () => page.mouse.click(r.x + 20, r.y + r.height - 6)
    await page.getByRole('button', { name: /^筛选/ }).click()
    await expect(popover).toBeVisible()
    // 落点得在屏内、不被浮层盖着，否则下面「没打开订单」是白过的
    const hit = await row.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x!, y!)), [r.x + 20, r.y + r.height - 6])
    expect(hit, `@${width} 落点在这一行上`).toBe(true)
    await clickRow()
    await expect(popover, `@${width} 浮层收起`).toHaveCount(0)
    // 订单详情是换地址打开的，给它一点时间，别在它跳之前就判过
    await page.waitForTimeout(300)
    expect(new URL(page.url()).hash, `@${width} 没打开订单`).toBe('#/billing/orders')
    await clickRow()
    await expect.poll(() => new URL(page.url()).hash, { message: `@${width} 再点一下照常打开` }).toMatch(/^#\/billing\/orders\/.+/)
  }
})

// 弹窗居中，里面多一行字整个弹窗就上下跳，正在点的按钮跟着挪走：切换、测试的结果都要有固定的位置
test('admin：弹窗里切换选项、测试连通后不变高（1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/billing/orders', width: 1280 })
  const dialog = page.getByRole('dialog')
  const height = async () => (await dialog.locator('form, [class*="dialogBody"]').first().boundingBox())!.height
  await page.getByRole('button', { name: '人工开单' }).click()
  const manual = await height()
  await dialog.getByRole('radio', { name: '线下已收款' }).click()
  await expect(dialog.getByLabel('线下凭证号')).toBeVisible()
  expect(Math.abs((await height()) - manual), '人工开单切到线下已收款').toBeLessThan(1)
  await visit(page, { path: '/payment/providers', width: 1280 })
  await page.getByRole('button', { name: '编辑' }).first().click()
  const provider = await height()
  const result = dialog.getByRole('status').last()
  const idle = await result.textContent()
  await dialog.getByRole('button', { name: '测试连通' }).click()
  await expect(result).not.toHaveText(idle!)
  expect(Math.abs((await height()) - provider), '渠道测试连通').toBeLessThan(1)
})

// 当前页签不带数，别的页签带：数字的位置一直留着，换页签时其余页签不能横移，否则连点两个页签会点偏。
// 12-24 之前数字跟着当前页签出现、消失，每换一次后面的页签横移 12px
test('admin：换页签时其余页签不横移（订单、支付、节点，1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/billing/orders', width: 1280 })
  for (const path of ['/billing/orders', '/payment/channels', '/nodes/nodes']) {
    await visit(page, { path, width: 1280 })
    const bar = page.getByRole('tablist').first()
    // 每个页签标签文字的左缘（数字不算）
    const lefts = () => bar.getByRole('tab').evaluateAll((tabs) => tabs.map((tab) => tab.firstElementChild!.getBoundingClientRect().left))
    const count = await bar.getByRole('tab').count()
    let badged = 0
    for (let i = 0; i < count; i++) {
      const before = await lefts()
      await bar.getByRole('tab').nth(i).click()
      await expect(bar.getByRole('tab').nth(i)).toHaveAttribute('aria-selected', 'true')
      const after = await lefts()
      const moved = Math.max(...after.map((x, n) => Math.abs(x - before[n]!)))
      expect(moved, `${path} 点第 ${i + 1} 个页签后其余页签的横向位移`).toBeLessThan(1)
      badged += await bar.getByRole('tab').nth(i).locator('[data-hidden]').count()
    }
    expect(badged, `${path} 假后端里至少有一个带数的页签（否则这条量不出东西）`).toBeGreaterThan(0)
  }
})

// 换页时标题和内容的左右边缘不动（xiaobai 12-25 录屏：我的套餐、选购、钱包、分销中心之间切，标题左右跳）。
// 12-25 之前内容列分 720 与 1040 两种宽度各自居中，1440 宽下每换一次跳 160px。显示滚动条：长页短页之间滚动条占不占宽也算在里面
test('customer：侧栏换页时，标题和内容列的左右边缘不动（1280 与 1440）', async ({ scrollbars: browser }) => {
  const page = await openApp(browser, 'customer', { path: '/subs', width: 1280 })
  const nav = page.getByRole('navigation', { name: '主导航' })
  const edges = () =>
    page.locator('main h1').evaluate((h1) => {
      const col = [...h1.closest('main')!.children].find((c) => c.contains(h1))!.getBoundingClientRect()
      const t = h1.getBoundingClientRect()
      return { title: t.left, top: t.top, left: col.left, right: col.right }
    })
  for (const width of [1280, 1440]) {
    await visit(page, { path: '/subs', width })
    const first = await edges()
    const links = await nav
      .getByRole('link')
      .evaluateAll((as) => as.map((a) => ({ name: a.textContent!.replace(/\d+$/, '').trim(), hash: new URL((a as HTMLAnchorElement).href).hash })))
    // 分销中心要后台开了分销才有；假后端开着，少了它就少量了录屏里的那一页
    expect(
      links.map((l) => l.name),
      `@${width} 侧栏`,
    ).toEqual(expect.arrayContaining(['我的套餐', '选购', '钱包', '分销中心']))
    for (const link of links) {
      const box = (await nav.locator(`a[href$="${link.hash}"]`).boundingBox())!
      await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2)
      await expect(page.locator('main h1'), `@${width} 点「${link.name}」`).toHaveText(link.name)
      const now = await edges()
      for (const key of ['title', 'top', 'left', 'right'] as const) {
        expect(Math.abs(now[key] - first[key]), `@${width} 「${link.name}」比「我的套餐」的 ${key} 位移`).toBeLessThan(1)
      }
    }
  }
})

test('customer：分销中心换筛选、换时间段、选套餐，旁边的东西不挪位（1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/reseller', width: 1280 })
  const box = async (name: string, locator: ReturnType<Page['locator']>) => {
    const r = await locator.boundingBox()
    expect(r, `${name} 看得见`).not.toBeNull()
    return r!
  }
  const stays = async (name: string, locator: ReturnType<Page['locator']>, act: () => Promise<void>) => {
    const before = await box(name, locator)
    await act()
    // 进场动效播完再量
    await page.waitForTimeout(400)
    const after = await box(name, locator)
    expect(Math.max(Math.abs(after.x - before.x), Math.abs(after.y - before.y)), `${name} 的位移`).toBeLessThan(1)
  }
  for (const width of [1280, 375]) {
    await visit(page, { path: '/reseller', width })
    // 「只看」以前在状态筛选前面插一个标签，又去掉各项的份数，整排右移 83px
    await stays(`状态筛选 @${width}`, page.getByRole('radio', { name: /^待激活/ }), async () => {
      await page.getByRole('button', { name: '筛选', exact: true }).click()
      await page.getByRole('menuitemcheckbox', { name: '3 天内到期' }).click()
    })
    await visit(page, { path: '/reseller', width })
    await page.getByRole('button', { name: '开订阅', exact: true }).click()
    const dialog = page.getByRole('dialog')
    await stays(`开订阅弹窗的标题 @${width}`, dialog.getByRole('heading', { name: '开订阅' }), async () => {
      await dialog.getByRole('combobox', { name: '套餐' }).click()
      await page.getByRole('option', { name: '标准版' }).click()
      await expect(dialog.getByRole('radio', { name: /1 个月/ })).toBeEnabled()
    })
    await dialog.getByRole('button', { name: '再想想' }).click()
    await expect(dialog).toHaveCount(0)
    await visit(page, { path: '/reseller?tab=stats', width })
    await stays(`统计的柱图 @${width}`, page.getByRole('slider', { name: '近 30 天每天扣款' }), () => page.getByRole('radio', { name: '今天' }).click())
  }
})

// 点开一笔订单：地址带上了那一笔，外框当成换页把人甩回页首，刚点的那行跑出去几百像素（12-24）；
// 上面开着的一张同时收起，也会把下面的行往上拽
test('customer：订单页点开一笔，被点的那行不挪位（375 与 1280）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/orders', width: 375 })
  for (const width of [375, 1280]) {
    await visit(page, { path: '/orders', width })
    const rows = page.locator('main button[aria-expanded]')
    // 换宽度时上一轮开着的那笔正在收起，等它收完
    await expect(page.getByRole('button', { name: '复制订单号' })).toHaveCount(0)
    for (const i of [1, 3]) {
      const row = rows.nth(i)
      await row.evaluate((e) => e.scrollIntoView({ block: 'center' }))
      const before = (await row.boundingBox())!
      await page.mouse.click(before.x + 40, before.y + before.height / 2)
      await expect(row).toHaveAttribute('aria-expanded', 'true')
      // 等这一笔展开停稳、上一笔收完再量：展开途中下面的行还在往下走，量早了连下一次点击都会点偏
      const settled = row.locator('xpath=..').locator('[data-settled]')
      await expect(settled.getByRole('button', { name: '复制订单号' })).toBeVisible()
      await expect(page.getByRole('button', { name: '复制订单号' })).toHaveCount(1)
      const after = (await row.boundingBox())!
      expect(Math.abs(after.y - before.y), `@${width} 第 ${i + 1} 行点开后的纵向位移`).toBeLessThan(1)
      // 点开后页面会按住这一行 0.6 秒，用户一按键就松手；不松手的话下面滚到下一行会被拉回来
      await page.keyboard.press('Shift')
    }
  }
})

// 从「我的」点进订单页：外框早就取过待支付，页面却等列表也到了才一起画，待支付卡插到骨架上面，
// 筛选条连同列表被顶下 274px（12-30，375 宽）。已在缓存的待支付要先画出来，列表晚到也顶不动筛选条
test('customer：站内点进订单页，列表晚到时筛选条不被待支付顶下去（375）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/me', width: 375 })
  await expect(page.getByText('笔待支付').first()).toBeAttached()
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  // 只扣住订单列表，待支付那一条照常（已在缓存里，本来也不会再取）
  await page.route(/\/v1\/orders\?/, async (route) => {
    if (!new URL(route.request().url()).searchParams.get('status')?.includes('pending_payment')) await held
    await route.continue()
  })
  await page.locator('main a[href$="/orders"]').click()
  // 待支付卡下面那一块：列表没到时是骨架（筛选条也画成骨架，读屏看不到），到了换成真的
  const below = page.locator('[data-slot="orders"] > :nth-child(2)')
  await expect(page.getByRole('region', { name: '待支付' })).toBeVisible()
  await expect(page.getByLabel('订单加载中')).toBeVisible()
  const before = (await below.boundingBox())!
  release()
  await expect(page.getByRole('radiogroup', { name: '订单状态' })).toBeVisible()
  const after = (await below.boundingBox())!
  expect(Math.abs(after.y - before.y), '列表到了把筛选条顶下去了').toBeLessThan(1)
})

// 换优惠码时页面留着上一份报价（不退回占位、不清掉填过的东西），那份的金额已经不对了，这段时间不能拿它下单
test('customer：换优惠码等新报价时，点按钮不下单，起的名字还在', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/checkout?new=6f1c2a10-0000-4000-8000-000000000003', width: 1280 })
  let release = () => {}
  const held = new Promise<void>((resolve) => (release = resolve))
  await page.route('**/v1/me/checkout/quote', async (route) => {
    if (route.request().postData()?.includes('AUTUMN26')) await held
    await route.continue()
  })
  const placed: string[] = []
  // 建单请求只记下、不放行：真下了单，同一个假后端上再跑一遍会被这张待付单挡住
  await page.route(/\/v1\/(orders|me\/subscriptions)$/, (route) => {
    if (route.request().method() !== 'POST') return route.continue()
    placed.push(route.request().postData() ?? '')
    return route.abort()
  })
  const name = page.getByRole('textbox', { name: /名字|备注/ })
  await name.fill('爸爸的手机')
  await page.getByRole('button', { name: '有优惠码？' }).click()
  await page.getByRole('textbox', { name: '优惠码' }).fill('autumn26')
  await page.getByRole('button', { name: '使用', exact: true }).click()
  await page.locator('#btn-submit').click({ force: true })
  await expect(page.locator('#btn-submit')).toBeDisabled()
  expect(placed, '新报价没回来就下单了').toEqual([])
  release()
  await expect(page.getByText('已用优惠码 AUTUMN26')).toBeVisible()
  await expect(name).toHaveValue('爸爸的手机')
  await page.locator('#btn-submit').click()
  await expect.poll(() => placed.length).toBe(1)
  expect(placed[0]).toContain('AUTUMN26')
})

// 换线路被拒（12-25 生产：渠道查单回「订单不存在」，服务端 409 payment_unverified）时原来那笔还有效：
// 付款按钮、二维码与「换条线路」都得留着，只多一句被拒的原因，不能只剩「换个付款方式」把客户卡死
test('customer：换条线路被拒后，原来那笔的收银台按钮和换条线路都还在（1280）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/orders', width: 1280 })
  const cashier = 'http://127.0.0.1/__cashier?intent=first'
  // 发起支付都在这里答：第一次给一笔假的意图，换线路回 409，假后端的状态一点不动（截图对比共用同一个假后端）
  await page.route(/\/v1\/orders\/[^/]+\/pay$/, async (route) => {
    const body = JSON.parse(route.request().postData() ?? '{}') as { expected_total: number; replace_intent_id?: string }
    if (body.replace_intent_id) return route.fulfill({ status: 409, json: { error: { code: 'payment_unverified', message: '请先核实付款记录，不要重复付款。' } } })
    return route.fulfill({ status: 201, json: { intent_id: 'first', http_method: 'GET', redirect_url: cashier, form_fields: {}, amount: body.expected_total, surcharge: 0, reused: false } })
  })
  await page.getByRole('region', { name: '待支付' }).getByRole('button', { name: '去支付' }).first().click()
  await page.getByRole('dialog').getByRole('button', { name: /^去支付 ¥/ }).click()
  const open = page.getByRole('link', { name: '在这台电脑上打开收银台' })
  await expect(open).toHaveAttribute('href', cashier)
  await page.getByRole('button', { name: '付款遇到问题？' }).click()
  await page.getByRole('button', { name: /^换条线路/ }).click()
  await page.getByRole('button', { name: /^换线路付 ¥/ }).click()
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(open).toHaveAttribute('href', cashier)
  await expect(page.getByRole('alert')).toContainText('没换成')
  await expect(page.getByRole('button', { name: /^换条线路/ })).toBeVisible()
  await expect(page.getByRole('button', { name: '用手机扫码打开收银台' })).toBeVisible()
})

// 付款页「换个付款方式」原来是 history.back() 退回确认页：确认页一报价就撞上刚下的这张单（409 order_pending），
// 只剩红框「你有一张还没付款的订单…取消后再买」，选不了别的方式（12-25 生产每小时报错分组，一天七八条）。
// 现在就在付款页上重选，还是这张单、换成新方式发起，不离开付款页、不再报价
test('customer：付款页换个付款方式就地重选，不退回确认页（1280）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/orders', width: 1280 })
  // 发起支付都在这里答，假后端的状态一点不动（截图对比共用同一个假后端）；记下每次发起的单与方式
  const paid: { order: string; method: string; expected_total: number }[] = []
  await page.route(/\/v1\/orders\/[^/]+\/pay$/, async (route) => {
    const body = JSON.parse(route.request().postData() ?? '{}') as { method: string; expected_total: number }
    paid.push({ order: route.request().url().split('/v1/orders/')[1]!.split('/')[0]!, method: body.method, expected_total: body.expected_total })
    return route.fulfill({ status: 201, json: { intent_id: `i${paid.length}`, http_method: 'GET', redirect_url: `http://127.0.0.1/__cashier?intent=i${paid.length}`, form_fields: {}, amount: body.expected_total, surcharge: 0, reused: false } })
  })
  // 借订单页「去支付」拿到假后端里那张待付单的单号与报价，再像从确认页过来那样进付款页
  await page.getByRole('region', { name: '待支付' }).getByRole('button', { name: '去支付' }).first().click()
  await page.getByRole('dialog').getByRole('button', { name: /^去支付 ¥/ }).click()
  await expect.poll(() => paid.length).toBe(1)
  const { order, method, expected_total } = paid[0]!
  await page.keyboard.press('Escape')
  await visit(page, { path: '/checkout?new=6f1c2a10-0000-4000-8000-000000000003&price=6f1c2a10-0000-4000-8000-000000000031', width: 1280 })
  await visit(page, { path: `/checkout/pay/${order}?k=new&m=epay%3A${method}&expected_total=${expected_total}`, width: 1280 })
  await expect.poll(() => paid.length).toBe(2)
  let quoted = 0
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().includes('/v1/me/checkout/quote')) quoted++
  })
  await page.getByRole('button', { name: '付款遇到问题？' }).click()
  await page.getByRole('button', { name: '换个付款方式' }).click()
  await page.getByRole('button', { name: /^付款方式：/ }).click()
  await page.getByRole('radio', { name: '微信支付' }).click()
  await page.getByRole('main').getByRole('button', { name: /^去支付 ¥/ }).click()
  await expect.poll(() => paid.length).toBe(3)
  expect(paid[2], '还是这张单、换成微信发起').toMatchObject({ order, method: 'wxpay' })
  expect(page.url()).toContain(`#/checkout/pay/${order}?`)
  expect(new URLSearchParams(page.url().split('?')[1]).get('m')).toBe('epay:wxpay')
  await expect(page.getByText(/还没付款/)).toHaveCount(0)
  expect(quoted, '换付款方式时又报了价（会撞上这张单）').toBe(0)
})

// 编辑、撤回只在消息的右键菜单里，消息上没有别的入口：鼠标、键盘、触屏长按哪一路断了都等于没这个功能
test('admin：工单消息的菜单右键、回车、长按都打得开，打开时对话不挪位', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/tickets?f=all', width: 1280 })
  await page.getByRole('link', { name: /想把套餐从标准版升级到专业版/ }).click()
  // 按文字找：菜单打开时其余内容对读屏隐藏，按角色就找不到了
  const mine = page.getByText('补差价后马上生效。')
  const items = page.getByRole('menuitem')
  const box = (await mine.boundingBox())!
  await page.mouse.click(box.x + 20, box.y + 12, { button: 'right' })
  await expect(items).toHaveText(['复制', '编辑', '撤回'])
  expect((await mine.boundingBox())!.y, '打开菜单后消息的位置').toBe(box.y)
  await page.keyboard.press('Escape')
  await expect(items).toHaveCount(0)

  // 从回复框往回走一步就到最后一条
  await page.getByRole('textbox', { name: '回复内容' }).focus()
  await page.keyboard.press('Shift+Tab')
  await page.keyboard.press('Enter')
  await expect(items).toHaveText(['复制', '编辑', '撤回'])
  await page.keyboard.press('Escape')
  await expect(items).toHaveCount(0)

  const cdp = await page.context().newCDPSession(page)
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: box.x + 20, y: box.y + 12 }] })
  await expect(items).toHaveText(['复制', '编辑', '撤回'])
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  await expect(items).toHaveCount(3)
})

// 弹窗打开时居中，之后顶边钉住：里面长出报错时只往下长，正在填的输入框不能跟着上移。
// 12-24 之前弹窗一直居中，优惠码表单空着提交变高 27px，整个弹窗上移 14px
test('admin：弹窗里长出报错时顶边不动（新建优惠码，1280）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/marketing/coupons', width: 1280 })
  await page.getByRole('button', { name: '新建', exact: true }).click()
  const panel = page.locator('dialog[open] [data-dialog-panel]')
  await expect(page.locator('dialog[open][data-pinned]')).toBeVisible()
  const before = (await panel.boundingBox())!
  await page.getByRole('dialog').getByRole('button', { name: '创建', exact: true }).click()
  await expect.poll(async () => (await panel.boundingBox())!.height, '空着提交后弹窗变高（否则这条量不出东西）').toBeGreaterThan(before.height + 10)
  const after = (await panel.boundingBox())!
  expect(Math.abs(after.y - before.y), '弹窗顶边的位移').toBeLessThan(1)
})

// 展开一段内容或校验不过时，被点的按钮不许挪：内容出在它下面，两种字一样宽
test('admin：点开细节后按钮不挪位（仪表盘与安全页，1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/dash', width: 1280 })
  const cases: [string, RegExp][] = [
    ['/dash', /正常的 \d+ 项$/],
    ['/dash', /^销售与续费/],
    ['/security/todo/behavior', /^证据链$/],
    ['/security/logs/access', /^请求 …/],
    ['/security/logs/ranking', /^\d+$/],
    ['/security/logs/history', /^查询$/],
  ]
  for (const width of [1280, 375]) {
    for (const [path, name] of cases) {
      await visit(page, { path, width })
      // 盯住元素本身：点完字会变（「证据链」变「收起」）
      const button = (await page.locator('main').locator('button, summary').filter({ hasText: name }).first().elementHandle())!
      await button.scrollIntoViewIfNeeded()
      const before = (await button.boundingBox())!
      const text = await page.locator('main').innerText()
      await page.mouse.click(before.x + before.width / 2, before.y + before.height / 2)
      await expect.poll(() => page.locator('main').innerText(), { message: `${path} ${name} 点了有反应` }).not.toBe(text)
      await page.waitForTimeout(400)
      const after = (await button.boundingBox())!
      expect(Math.abs(after.y - before.y), `${path} ${name} @${width} 纵向位移`).toBeLessThan(1)
      expect(Math.abs(after.x - before.x), `${path} ${name} @${width} 横向位移`).toBeLessThan(1)
    }
  }
})

// 长按按钮单击没按满时文字换成「按住 N 秒确认」，比原来的字长：按钮要事先按它留好宽度，旁边的「取消」不能被挤走。
// 12-24 之前按钮跟着文字变宽，「取消」左移 39px，2 秒后又弹回去
test('admin：长按按钮单击后旁边的「取消」不挪位（停用账号，1280）', async ({ browser }) => {
  const state = openStates('admin').find((x) => x.name === 'users-disable')!
  const page = await openApp(browser, 'admin', { path: state.path, width: 1280 })
  const box = await openState(page, state, 1280)
  const hold = box.getByRole('button', { name: /^按住/ }).first()
  const cancel = box.getByRole('button', { name: '取消', exact: true })
  const before = { cancel: (await cancel.boundingBox())!, hold: (await hold.boundingBox())! }
  await hold.click()
  await expect(hold).toHaveAccessibleName(/按住 [\d.]+ 秒确认/)
  const after = { cancel: (await cancel.boundingBox())!, hold: (await hold.boundingBox())! }
  expect(Math.abs(after.cancel.x - before.cancel.x), '「取消」的横向位移').toBeLessThan(1)
  expect(Math.abs(after.hold.width - before.hold.width), '长按按钮的宽度变化').toBeLessThan(1)
})

// 「添加到 App」：宽屏的弹层顶边钉住、碰底就在里面滚，手机上定高，里面怎么变都不挪弹层。
// 12-25 xiaobai 录屏：展开「其他 App」后弹层碰底上移 136px，刚点的那一行和上面的分段一起跑了。720 高时 Mac 换到 iPhone 多一行正好碰底
test('customer：「添加到 App」里换设备、切别的设备、复制说明、展开二维码，弹层和刚点的都不挪位（1280×720 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/subs', width: 1280 })
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
  for (const [width, h] of [[1280, 720], [375, 812]] as const) {
    await visit(page, { path: '/subs', width })
    await page.setViewportSize({ width, height: h })
    await page.getByRole('button', { name: '添加到 App' }).first().click()
    const dialog = page.getByRole('dialog')
    const title = dialog.getByRole('heading', { name: /添加到 App$/ })
    await expect(page.locator('dialog[open][data-pinned]')).toBeVisible()
    const steps = [
      dialog.getByRole('radio', { name: 'iPhone' }),
      dialog.getByRole('radio', { name: 'Windows' }),
      dialog.getByRole('radio', { name: 'Mac' }),
      dialog.getByRole('radio', { name: '别的设备' }),
      dialog.getByRole('radio', { name: '安卓' }).last(),
      dialog.getByRole('button', { name: '复制链接和说明，发给对方' }),
      dialog.getByRole('button', { name: /让他扫码$/ }),
      dialog.getByRole('radio', { name: '这台设备' }),
    ]
    for (const step of steps) {
      // 盯住元素本身：复制后按钮的字会变
      const el = (await step.elementHandle())!
      const before = { el: (await el.boundingBox())!, title: (await title.boundingBox())! }
      await page.mouse.click(before.el.x + before.el.width / 2, before.el.y + before.el.height / 2)
      await page.waitForTimeout(300)
      const after = { el: (await el.boundingBox())!, title: (await title.boundingBox())! }
      const name = `${await el.evaluate((e) => e.textContent?.trim())} @${width}`
      expect(Math.abs(after.el.y - before.el.y), `${name} 被点的纵向位移`).toBeLessThan(1)
      expect(Math.abs(after.title.y - before.title.y), `${name} 弹层标题的纵向位移`).toBeLessThan(1)
    }
    // 复制真成功了（最后切回了这台设备，原文挂着、看不见）：否则「复制后原文出在按钮下面」这一步没量到
    await expect(dialog.getByText(/^已复制。/)).toHaveCount(1)
    await dialog.getByRole('button', { name: '关闭' }).click()
    await expect(dialog).toHaveCount(0)
  }
})

// 进出排序时右端多出「取消」、按钮换字：12-25 之前「取消」在按钮右边，点一下「调整排序」按钮横移 23px
// 手机上行右侧那一格少了状态、菜单，行变矮、名称少折一行，下面的行上移最多 129.5px
test('admin：节点页点「调整排序」，按钮和各行都不挪位（1280 与 375）', async ({ browser }) => {
  const page = await openApp(browser, 'admin', { path: '/nodes/nodes', width: 1280 })
  for (const width of [1280, 375]) {
    await visit(page, { path: '/nodes/nodes', width })
    // 按名称格对上每一行；排序时末尾会多出平时收着的落地节点，只比原来就在的
    const lines = () => page.evaluate(() => Object.fromEntries([...document.querySelectorAll<HTMLElement>('main button[class*="nameCell"]')].map((el) => {
      const r = el.parentElement!.getBoundingClientRect()
      return [el.title, { y: r.y, height: r.height }]
    })))
    const rows = await lines()
    expect(Object.keys(rows).length, `@${width} 有节点行`).toBeGreaterThan(5)
    const before = (await page.getByRole('button', { name: '调整排序' }).boundingBox())!
    await page.mouse.click(before.x + before.width / 2, before.y + before.height / 2)
    const done = page.getByRole('button', { name: '完成排序' })
    await expect(done).toBeVisible()
    const after = (await done.boundingBox())!
    for (const k of ['x', 'y', 'width'] as const) expect(Math.abs(after[k] - before[k]), `@${width} 按钮的 ${k}`).toBeLessThan(1)
    const sorted = await lines()
    for (const [name, r] of Object.entries(rows)) {
      expect(Math.abs(sorted[name]!.y - r.y), `@${width} ${name} 的位置`).toBeLessThan(1)
      expect(Math.abs(sorted[name]!.height - r.height), `@${width} ${name} 的行高`).toBeLessThan(1)
    }
    await page.getByRole('button', { name: '取消', exact: true }).click()
  }
})

// 确认页去付款页是替换跳转（返回不该再回到会被这张单拦下的确认页）。外框曾把替换也算一步：
// 新标签直接打开确认页下单，付款页点「‹ 返回」就 history.back() 跳出了应用（12-30）。
test('customer：直接打开确认页下单，付款页点返回留在应用里', async ({ browser }) => {
  const page = await openApp(browser, 'customer', { path: '/plans', width: 375 })
  const link = page.getByRole('link', { name: /家庭版/ }).first()
  await link.waitFor()
  const target = await link.getAttribute('href')
  const tab = await page.context().newPage()
  await tab.goto(`/${target}`)
  const submit = tab.locator('#btn-submit')
  await submit.waitFor()
  await submit.click()
  await tab.waitForURL(/#\/checkout\/pay\//)
  await tab.getByRole('button', { name: /返回/ }).first().click()
  await expect(tab, '返回跳出了应用').toHaveURL(new RegExp(`^${baseURL('customer').replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}/?#/orders`))
  // 这张待付单会挡住同一个假后端上别的用例再买家庭版：取消掉
  await tab.getByRole('region', { name: '待支付' }).locator('div', { hasText: /^家庭版/ }).getByRole('button', { name: '取消订单' }).first().click()
  await tab.getByRole('dialog', { name: '取消这笔订单？' }).getByRole('button', { name: '取消订单' }).click()
  await expect(tab.getByRole('region', { name: '待支付' }).getByText(/^家庭版/)).toHaveCount(0)
})

// 充值金额框里回车时手续费还在报价，会排队等报价回来再提交。排队曾只记「按过回车」：
// 报价回来前改选 ¥500 或关掉弹层，报价一到就按 ¥500、或在弹层外悄悄建单（12-30 合入前审查）。
test('customer：充值回车排队后改选金额或关弹层，报价回来不建单', async ({ browser }) => {
  for (const after of ['改选', '关弹层'] as const) {
    const page = await openApp(browser, 'customer', { path: '/wallet', width: 375 })
    await page.getByRole('button', { name: '充值', exact: true }).first().click()
    const dialog = page.getByRole('dialog', { name: '充值' })
    await dialog.getByRole('radio', { name: '其他' }).click()
    let release = () => {}
    const held = new Promise<void>((resolve) => (release = resolve))
    await page.route('**/v1/payment-methods*', async (route) => {
      await held
      await route.continue()
    })
    const placed: string[] = []
    await page.route('**/v1/me/topups', (route) => {
      placed.push(route.request().postData() ?? '')
      return route.abort()
    })
    const amount = dialog.getByRole('textbox', { name: /其他金额/ })
    await amount.fill('37')
    await page.waitForTimeout(400)
    await amount.press('Enter')
    if (after === '改选') await dialog.getByRole('radio', { name: '¥500' }).click()
    else await page.keyboard.press('Escape')
    release()
    await page.waitForTimeout(1500)
    expect(placed, `${after}后不该建单`).toEqual([])
    await page.context().close()
  }
})
