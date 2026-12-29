import { randomUUID } from 'node:crypto'
import { customerGet, customerToken, newUser, type User } from './api.ts'
import { PUB } from './env.ts'
import { agreeTerms, expect, newContext, openCustomer, step, test } from './fixtures.ts'

// ============================================================================
//  用户端 S1：刷新后保持登录。访问令牌只在内存，不进任何存储；刷新页面后凭 HttpOnly 的
//  refresh cookie（pandora_rt，Path=/v1/auth）换回 access。localStorage 里只有不含秘密的登录标志
// ============================================================================

test('S1：刷新后保持登录', async ({ browser }) => {
  const page = await openCustomer(browser, await newUser('s1'))

  await step(page, 'S1', async () => {
    const rt = (await page.context().cookies()).find((c) => c.name === 'pandora_rt')
    expect(rt, '登录后浏览器存下了 refresh cookie').toBeTruthy()
    expect(rt!.httpOnly, 'refresh cookie 是 HttpOnly').toBe(true)
    expect(rt!.path, 'refresh cookie 只随 /v1/auth 发出').toBe('/v1/auth')
    const storage = await page.evaluate(() => ({ keys: Object.keys(localStorage), hint: localStorage.getItem('pandora-customer-session') }))
    expect(storage.hint, '登录标志').toBe('1')
    expect(storage.keys.filter((k) => k.endsWith('-token')), 'localStorage 里没有令牌键').toEqual([])

    await page.reload()
    await expect(page.getByRole('navigation', { name: '主导航' })).toBeVisible()
    await expect(page.getByLabel('邮箱')).toHaveCount(0)
    return '登录后有 HttpOnly 的 pandora_rt（Path=/v1/auth），localStorage 只有登录标志、没有令牌；刷新后仍是登录态，看到主导航'
  })
})

// ============================================================================
//  用户端 S2：改名前就登录着的浏览器，换成新版页面后不掉线（N1，2026-11-30）。
//  旧版本把登录标志与外观缓存存在 pandora-portal-session / pandora-portal-appearance；新版由 theme-boot.js
//  首帧前搬到 pandora-customer-*。这里先真登录拿到有效的 refresh cookie，再把 localStorage 改回旧版的样子，
//  刷新：全程不出现登录表单，主导航出来，外观缓存在首帧前就套上，旧键被删掉。
//  搬迁代码删掉时（2027-01-29 起）这条一起删
// ============================================================================

test('S2：改名前的登录标志与外观缓存，换新版页面后仍登录、外观不丢', async ({ browser }) => {
  const page = await openCustomer(browser, await newUser('s2'))

  await step(page, 'S2', async () => {
    const brand = '#7a3b8f'
    await page.evaluate((brand) => {
      // 旧版留下的样子：只有旧键，没有新键
      localStorage.removeItem('pandora-customer-session')
      localStorage.removeItem('pandora-customer-appearance')
      localStorage.setItem('pandora-portal-session', '1')
      localStorage.setItem('pandora-portal-appearance', JSON.stringify({ v: 1, light: { '--brand': brand }, dark: { '--brand': brand } }))
    }, brand)
    // 每次加载都从头记：登录表单出现过没有、theme-boot 首帧前第一次写到 <html> 上的品牌色
    await page.addInitScript(() => {
      const w = window as unknown as { __n1: { sawLogin: boolean; firstBrand: string | null } }
      w.__n1 = { sawLogin: false, firstBrand: null }
      new MutationObserver(() => {
        if (w.__n1.firstBrand === null) {
          const v = document.documentElement.style.getPropertyValue('--brand')
          if (v) w.__n1.firstBrand = v
        }
        if (document.querySelector('input[type=email]')) w.__n1.sawLogin = true
      }).observe(document, { subtree: true, childList: true, attributes: true, attributeFilter: ['style'] })
    })

    await page.reload()
    await expect(page.getByRole('navigation', { name: '主导航' })).toBeVisible()
    await expect(page.getByLabel('邮箱')).toHaveCount(0)
    const seen = await page.evaluate(() => ({
      n1: (window as unknown as { __n1: { sawLogin: boolean; firstBrand: string | null } }).__n1,
      session: localStorage.getItem('pandora-customer-session'),
      left: Object.keys(localStorage).filter((k) => k.startsWith('pandora-portal-')),
    }))
    expect(seen.n1.sawLogin, '刷新过程中没出现过登录表单').toBe(false)
    expect(seen.n1.firstBrand, '首帧前套上的是旧缓存里的品牌色').toBe(brand)
    expect(seen.session, '登录标志搬到了新键').toBe('1')
    expect(seen.left, '旧键都删了').toEqual([])
    return '只留旧版的登录标志与外观缓存后刷新：没出现登录表单，主导航出来；首帧前套上了缓存的品牌色；新键在、旧键删了'
  })
})

// ============================================================================
//  用户端 S3：注册请求已在服务器上建好账号、回包在路上丢了。再点一次服务端只会回「注册已过期」，
//  重新获取也收不到验证码（已注册的邮箱不发），所以页面要用手上的邮箱和密码直接登进去
// ============================================================================

test('S3：注册的回包丢了，再点一次直接登录', async ({ browser }) => {
  const page = await (await newContext(browser, PUB)).newPage()

  await step(page, 'S3', async () => {
    let created = 0
    await page.route('**/v1/auth/register/complete', async (route) => {
      if (created) return route.continue()
      created = (await route.fetch()).status()
      return route.abort('connectionreset')
    })
    await page.goto('/#/register')
    await page.getByLabel('邮箱').fill(`lost-${randomUUID()}@example.test`)
    await page.getByLabel('设置密码', { exact: true }).fill(`Lost-${randomUUID()}`)
    const register = page.getByRole('button', { name: '注册', exact: true })
    await register.click()
    await expect(page.getByText('网络连接失败，请检查网络后重试')).toBeVisible()
    expect(created, '服务器上账号已经建好').toBe(201)

    await register.click()
    await expect(page.getByText('注册成功，欢迎使用')).toBeVisible()
    await agreeTerms(page)
    // 同意记在服务端：刷新后不再出现协议页
    await page.reload()
    await expect(page.getByRole('navigation', { name: '主导航' })).toBeVisible()
    await expect(page.getByRole('heading', { name: '安全使用协议' })).toBeHidden()
    return '第一次注册服务器回 201、浏览器断线，页面提示检查网络后重试；再点一次直接登录，同意协议后看到主导航，刷新后不再出现协议页'
  })
})

// ============================================================================
//  用户端 S4：注册后的自动登录还没回来，用户切去登录另一个账号。晚到的那次登录不能盖掉他刚登录的账号
// ============================================================================

test('S4：自动登录没回来就改登另一个账号，晚到的响应不顶替', async ({ browser }) => {
  const other = await newUser('s4')
  const page = await (await newContext(browser, PUB)).newPage()

  await step(page, 'S4', async () => {
    const mine = `late-${randomUUID()}@example.test`
    let release = () => {}
    const gate = new Promise<void>((resolve) => (release = resolve))
    let held = () => {}
    const reached = new Promise<void>((resolve) => (held = resolve))
    let finished = Promise.resolve()
    await page.route('**/v1/auth/login', async (route) => {
      if ((route.request().postDataJSON() as { email: string }).email !== mine) return route.continue()
      // 来源检查认 Sec-Fetch-Site，经 route.fetch 重发时它会丢
      const response = await route.fetch({ headers: { ...(await route.request().allHeaders()), 'sec-fetch-site': 'same-origin' } })
      expect(response.status(), '自动登录在服务器上成功了').toBe(200)
      held()
      // 页面已经取消这次请求时，补上响应会报错，正是想要的结果
      finished = gate.then(() => route.fulfill({ response })).catch(() => undefined)
      return finished
    })
    await page.goto('/#/register')
    await page.getByLabel('邮箱').fill(mine)
    await page.getByLabel('设置密码', { exact: true }).fill(`Late-${randomUUID()}`)
    await page.getByRole('button', { name: '注册', exact: true }).click()
    await reached

    await page.getByRole('radio', { name: '登录', exact: true }).click()
    await page.getByLabel('邮箱').fill(other.email)
    await page.getByLabel('密码', { exact: true }).fill(other.password)
    await page.getByRole('button', { name: '登录', exact: true }).click()
    await expect(page.getByRole('navigation', { name: '主导航' })).toBeVisible()

    release()
    await finished
    // 给晚到的响应落地的时间：没取消的话，这时 cookie 已被它换掉
    await page.waitForTimeout(500)
    const [me] = await Promise.all([page.waitForResponse((r) => r.url().endsWith('/v1/me') && r.ok()), page.reload()])
    expect(((await me.json()) as { email: string }).email, '刷新后仍是刚登录的账号').toBe(other.email)
    return '注册后的自动登录压着不回，切到登录页签登录另一个账号，再放行：刷新后仍是后登录的那个账号'
  })
})

// ============================================================================
//  用户端 S5：A 点了同意、请求还没回来（回来是 401），别的标签页退出、本页改登 B。
//  401 之后客户端会刷新、拿当时的令牌重放：不能把 B 记成已同意，B 的协议页也不能消失
// ============================================================================

test('S5：同意没回来就换了账号，同意不记到新账号上', async ({ browser }) => {
  const a = await newUser('s5a', { agreed: false })
  const b = await newUser('s5b', { agreed: false })
  const context = await newContext(browser, PUB)
  const page = await context.newPage()
  const signIn = async (u: User) => {
    await page.getByLabel('邮箱').fill(u.email)
    await page.getByLabel('密码', { exact: true }).fill(u.password)
    await page.getByRole('button', { name: '登录', exact: true }).click()
    await expect(page.getByRole('heading', { name: '安全使用协议' })).toBeVisible()
  }

  await step(page, 'S5', async () => {
    let posts = 0
    let release = () => {}
    const gate = new Promise<void>((resolve) => (release = resolve))
    let held = () => {}
    const reached = new Promise<void>((resolve) => (held = resolve))
    let finished = Promise.resolve()
    await page.route('**/v1/me/terms', async (route) => {
      posts += 1
      if (posts > 1) return route.continue()
      held()
      // 页面已经取消这次请求时，补上响应会报错，正是想要的结果
      finished = gate
        .then(() => route.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unauthorized', message: '登录已失效' } }) }))
        .catch(() => undefined)
      return finished
    })
    await page.goto('/#/login')
    await signIn(a)
    await page.getByRole('button', { name: '我已阅读并同意' }).click()
    await reached

    // 另一个标签页退出：本页跟着退回登录页
    const other = await context.newPage()
    await other.goto('/')
    await other.getByRole('button', { name: '不同意，退出登录' }).click()
    await expect(page.getByLabel('密码', { exact: true })).toBeVisible()
    await other.close()
    await signIn(b)

    release()
    await finished
    // 给 401 之后的刷新与重放落地的时间：没取消的话，这时 B 已被记成同意
    await page.waitForTimeout(1000)
    expect(posts, '同意只发了 A 那一次，没有用 B 的令牌重放').toBe(1)
    await expect(page.getByRole('heading', { name: '安全使用协议' })).toBeVisible()
    const me = await customerGet(await customerToken(b), '/v1/me')
    expect(me.terms_accepted_at, 'B 在服务端仍未同意').toBeNull()
    return 'A 点同意后请求压着，另一个标签页退出、本页改登 B，再放回 401：没有用 B 的令牌重放，B 仍停在协议页、服务端仍未同意'
  })
})
