import { newUser } from './api.ts'
import { expect, openCustomer, step, test } from './fixtures.ts'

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
//  搬迁代码删掉时（见 docs/backlog.md）这条一起删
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
