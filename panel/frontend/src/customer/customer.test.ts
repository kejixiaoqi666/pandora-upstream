import { describe, expect, it, vi } from 'vitest'
import { parseHash } from '../core/router'
import { darkBrandTokens } from '../styles/brand-palette'
import { deviceReport } from './device-probe'
import { APPEARANCE_CACHE_KEY, pickThemeTokens, customerBranding, readThemeCache, themeCacheValue, writeThemeCache } from './appearance'
import type { Appearance } from './queries'
import {
  authTabFromPath,
  isHomePath,
  LOGIN_PATH,
  mailLoginTokenFromHash,
  quickLoginLink,
  quickLoginTokenFromHash,
  quickLoginTokenFromInput,
  readStoredInvite,
  REGISTER_PATH,
  takeInviteFromUrl,
  INVITE_STORAGE_KEY,
} from './entry-links'
import { LANDING_STORAGE_KEY, clearLanding, readLanding, recordLanding } from './landing'
import { hasServerHome, homeOS, landingUrl, setHomeHidden, HOME_ATTR } from './home'
import { HIDDEN_TITLE_PAGES, PAGES, SIDE_GROUPS, TAB_PAGES, resolvePage, sideOwner, subPageHead, tabLabel, tabOwner } from './pages'
import { displayName } from './queries'

describe('pages', () => {
  it('resolves known pages and sends everything else to 我的套餐', () => {
    expect(resolvePage('/orders')).toEqual({ page: 'orders', rest: [], canonical: '/orders' })
    expect(resolvePage('/').canonical).toBe('/subs')
    expect(resolvePage('/overview').canonical).toBe('/subs')
    expect(resolvePage('/nope').canonical).toBe('/subs')
    expect(resolvePage('/nope/abc')).toEqual({ page: 'subs', rest: [], canonical: '/subs' })
    expect(resolvePage('/constructor').canonical).toBe('/subs')
    expect(resolvePage('/subs/abc/traffic')).toEqual({ page: 'subs', rest: ['abc', 'traffic'], canonical: '/subs/abc/traffic' })
  })

  it('子页按地址先给出页头：直接打开、刷新时第一帧就是子页标题并带返回，不先画「我的套餐」再插返回那一行', () => {
    const head = (path: string) => {
      const { page, rest } = resolvePage(path)
      return subPageHead(page, rest)
    }
    expect(head('/subs/abc/traffic')).toEqual({ title: '流量不够', parent: '/subs' })
    expect(head('/subs/abc/detail')?.title).toBe('节点和每天用量')
    expect(head('/subs/abc/change')?.title).toBe('换个套餐')
    expect(head('/subs/abc/rotated')).toEqual({ title: '完成', parent: '/subs?c=abc' })
    expect(head('/subs/new')?.title).toBe('再买一份')
    expect(head('/checkout')?.title).toBe('确认')
    expect(head('/checkout/pay/o1')?.title).toBe('付款')
    expect(head('/checkout/done/o1')?.title).toBe('完成')
    // 不是子页的地址照旧用 PAGES 的标题、不给返回
    expect(head('/subs')).toBeNull()
    expect(head('/subs/abc')).toBeNull()
    expect(head('/subs/abc/nope')).toBeNull()
    expect(head('/wallet/redeem/done')).toBeNull()
  })

  it('resolves pages on engines without Object.hasOwn (Chromium < 93)', () => {
    // 生产报错 err-a7eefa80c092：安卓 Chromium 92 打开用户端，路由判断抛 TypeError 白屏
    // vitest 的断言自己也用 Object.hasOwn，所以删掉期间只调被测函数，放回后再断言
    const descriptor = Object.getOwnPropertyDescriptor(Object, 'hasOwn')!
    Reflect.deleteProperty(Object, 'hasOwn')
    let known, unknown
    try {
      known = resolvePage('/orders/x')
      unknown = resolvePage('/constructor')
    } finally {
      Object.defineProperty(Object, 'hasOwn', descriptor)
    }
    expect(known).toEqual({ page: 'orders', rest: ['x'], canonical: '/orders/x' })
    expect(unknown.canonical).toBe('/subs')
  })

  it('hands the segments after the page to it as rest', () => {
    expect(resolvePage('/orders/ORD20260924-X1')).toEqual({ page: 'orders', rest: ['ORD20260924-X1'], canonical: '/orders/ORD20260924-X1' })
    expect(resolvePage('/tickets/abc/')).toEqual({ page: 'tickets', rest: ['abc'], canonical: '/tickets/abc' })
    expect(resolvePage('/help/%E5%85%A5%E9%97%A8')).toEqual({ page: 'help', rest: ['入门'], canonical: '/help/%E5%85%A5%E9%97%A8' })
    expect(resolvePage('/orders//x').canonical).toBe('/orders/x')
    expect(resolvePage('/orders/%E0%A4%A').canonical).toBe('/orders')
  })

  it('桌面没有「我的」页，落回我的套餐', () => {
    expect(resolvePage('/me')).toEqual({ page: 'me', rest: [], canonical: '/me' })
    expect(resolvePage('/me', { desktop: true })).toEqual({ page: 'subs', rest: [], canonical: '/subs' })
    expect(resolvePage('/orders', { desktop: true }).page).toBe('orders')
  })

  it('侧栏三组、底部标签栏四项（样稿 v5）', () => {
    expect(SIDE_GROUPS.map((g) => g.map((p) => PAGES[p]))).toEqual([
      ['我的套餐', '选购', '钱包'],
      // 「分销中心」只在后台开了分销时由外框显示（useResellerEntry）
      ['订单', '邀请返利', '分销中心'],
      ['消息', '工单支持', '帮助中心', '账号安全'],
    ])
    expect(TAB_PAGES.map(tabLabel)).toEqual(['套餐', '选购', '钱包', '我的'])
  })

  it('高亮：确认页都不亮，手机上「我的」收下其余页面', () => {
    expect(sideOwner('checkout')).toBeNull()
    expect(sideOwner('me')).toBeNull()
    expect(sideOwner('orders')).toBe('orders')
    expect(tabOwner('checkout')).toBeNull()
    expect(tabOwner('wallet')).toBe('wallet')
    expect(tabOwner('orders')).toBe('me')
    expect(tabOwner('account')).toBe('me')
  })

  it('隐藏标题', () => {
    expect(HIDDEN_TITLE_PAGES.has('me')).toBe(true)
  })
})

describe('invite links', () => {
  function env(search: string, hash = '') {
    const data = new Map<string, string>()
    return {
      location: { search, pathname: '/', hash },
      history: { replaceState: vi.fn() },
      storage: { getItem: (k: string) => data.get(k) ?? null, setItem: (k: string, v: string) => void data.set(k, v) },
      data,
    }
  }

  it('upper-cases and stores the code, then strips only the invite param', () => {
    const e = env('?invite=k7q2&utm=x', '#/overview')
    expect(takeInviteFromUrl(e)).toBe('K7Q2')
    expect(e.data.get(INVITE_STORAGE_KEY)).toBe('K7Q2')
    expect(e.history.replaceState).toHaveBeenCalledWith(null, '', '/?utm=x#/overview')
    expect(readStoredInvite(e)).toBe('K7Q2')
  })

  it('does nothing without an invite', () => {
    const e = env('?utm=x')
    expect(takeInviteFromUrl(e)).toBeNull()
    expect(e.history.replaceState).not.toHaveBeenCalled()
  })
})

describe('landing source', () => {
  function env(search: string, referrer: string) {
    const data = new Map<string, string>()
    return {
      location: { search, hostname: 'panel.example.test' },
      referrer,
      storage: {
        getItem: (k: string) => data.get(k) ?? null,
        setItem: (k: string, v: string) => void data.set(k, v),
        removeItem: (k: string) => void data.delete(k),
      },
      data,
    }
  }
  const t0 = Date.parse('2026-12-01T08:00:00Z')

  it('keeps host only, lower-cases from, upper-cases invite', () => {
    const e = env('?from=TG_Group&invite=k7q2&x=1', 'https://www.Forum.example.org/thread/42?secret=1')
    recordLanding(e, t0)
    expect(readLanding(e, t0)).toEqual({
      referrer_host: 'forum.example.org',
      channel: 'tg_group',
      invite_code: 'K7Q2',
      landed_at: '2026-12-01T08:00:00.000Z',
    })
    expect(e.data.get(LANDING_STORAGE_KEY)).not.toContain('thread')
  })

  it('first landing with a source wins for 30 days, then a new one replaces it', () => {
    const e = env('', 'https://panel.example.test/#/plans')
    recordLanding(e, t0)
    expect(readLanding(e, t0)).toBeNull() // 本站跳转、没带标记：不记
    e.location.search = '?utm_source=newsletter'
    recordLanding(e, t0)
    e.location.search = '?from=tg'
    recordLanding(e, t0 + 29 * 86400_000)
    expect(readLanding(e, t0 + 29 * 86400_000)?.channel).toBe('newsletter')
    expect(readLanding(e, t0 + 30 * 86400_000)).toBeNull()
    recordLanding(e, t0 + 30 * 86400_000)
    expect(readLanding(e, t0 + 30 * 86400_000)?.channel).toBe('tg')
    clearLanding(e)
    expect(readLanding(e, t0 + 30 * 86400_000)).toBeNull()
  })

  it('drops values that are not plain tags', () => {
    const e = env('?from=%E4%B8%AD%E6%96%87&invite=a-b', 'android-app://com.example.app/')
    recordLanding(e, t0)
    expect(readLanding(e, t0)).toBeNull()
    // 不记 IP：IP 字面量的来路丢掉，同一次落地的渠道照记
    for (const ref of ['http://203.0.113.7/x', 'http://[2001:db8::1]/']) {
      const ip = env('?from=tg', ref)
      recordLanding(ip, t0)
      expect(readLanding(ip, t0)).toEqual({ channel: 'tg', landed_at: '2026-12-01T08:00:00.000Z' })
    }
  })
})

describe('quick-login tokens', () => {
  const token = 'aB3_-xYz09aB3_-xYz09aB3_-xYz09aB3_-xYz09aB3'
  it('reads the token from the hash link', () => {
    expect(quickLoginTokenFromHash(`#/quick-login/${token}`)).toBe(token)
    expect(quickLoginTokenFromHash('#/overview')).toBeNull()
  })

  it('accepts a pasted link or a bare token, rejects junk', () => {
    expect(quickLoginTokenFromInput(`https://customer.example/#/quick-login/${token}`)).toBe(token)
    expect(quickLoginTokenFromInput(`  ${token} `)).toBe(token)
    expect(quickLoginTokenFromInput('https://customer.example/q/abc')).toBeNull()
    expect(quickLoginTokenFromInput('not a token!')).toBeNull()
    expect(quickLoginTokenFromInput('')).toBeNull()
  })

  it('the link the account page builds is the one the login page reads back (hash form, relative to the entry page)', () => {
    const link = quickLoginLink(token, 'https://customer.example/#/account?x=1')
    expect(link).toBe(`https://customer.example/#/quick-login/${token}`)
    expect(quickLoginTokenFromInput(link)).toBe(token)
    expect(quickLoginLink(token, 'https://example.com/customer/index.html#/account')).toBe(`https://example.com/customer/#/quick-login/${token}`)
  })
})

describe('mail-login tokens', () => {
  it('reads the token from the hash link', () => {
    expect(mailLoginTokenFromHash('#/mail-login/abc_DEF-1')).toBe('abc_DEF-1')
    expect(mailLoginTokenFromHash('#/quick-login/x')).toBeNull()
    expect(mailLoginTokenFromHash('#/subs')).toBeNull()
    expect(mailLoginTokenFromHash('')).toBeNull()
  })
})

describe('home entry', () => {
  it('maps hash paths to auth tabs and home path', () => {
    expect(authTabFromPath(parseHash('#/login').path)).toBe('login')
    expect(authTabFromPath(parseHash('#/register').path)).toBe('reg')
    expect(authTabFromPath(parseHash('#/register/').path)).toBe('reg')
    expect(authTabFromPath(parseHash('#/subs').path)).toBeNull()
    expect(authTabFromPath(parseHash('#/').path)).toBeNull()
    expect(authTabFromPath(parseHash('').path)).toBeNull()

    expect(isHomePath(parseHash('').path)).toBe(true)
    expect(isHomePath(parseHash('#').path)).toBe(true)
    expect(isHomePath(parseHash('#/').path)).toBe(true)
    expect(isHomePath(parseHash('#/login').path)).toBe(false)
    expect(isHomePath(parseHash('#/subs').path)).toBe(false)

    expect(LOGIN_PATH).toBe('/login')
    expect(REGISTER_PATH).toBe('/register')
  })

  it('detects server home fragment and toggles data-home', () => {
    expect(hasServerHome({ getElementById: (id: string) => (id === 'ph-home' ? ({} as HTMLElement) : null) })).toBe(true)
    expect(hasServerHome({ getElementById: () => null })).toBe(false)

    const root = {
      setAttribute: vi.fn(),
      removeAttribute: vi.fn(),
    }
    setHomeHidden(true, root)
    expect(root.setAttribute).toHaveBeenCalledWith(HOME_ATTR, 'off')
    setHomeHidden(false, root)
    expect(root.removeAttribute).toHaveBeenCalledWith(HOME_ATTR)
  })

  it('points the signed-out logo at the landing page: in-page on the main domain, the main domain from an alias, nowhere without a landing page', () => {
    const page = (home: boolean, canonical: string | null, origin = 'https://qq.example.test') => ({
      getElementById: (id: string) => (home && id === 'ph-home' ? ({} as HTMLElement) : null),
      querySelector: () => (canonical === null ? null : ({ getAttribute: () => canonical } as unknown as Element)),
      location: { origin } as Location,
    })
    expect(landingUrl(page(true, 'https://qq.example.test/'))).toBe('#/')
    expect(landingUrl(page(true, 'https://qq.example.test/', 'https://alt.example.test'))).toBe('https://qq.example.test/')
    expect(landingUrl(page(true, null))).toBe('#/')
    expect(landingUrl(page(true, 'javascript:alert(1)', 'https://alt.example.test'))).toBe('#/')
    expect(landingUrl(page(false, 'https://qq.example.test/', 'https://alt.example.test'))).toBeNull()
  })

  it('guesses the download tab from the user agent (data-os in home_render.go)', () => {
    expect(homeOS('Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)')).toBe('ios')
    expect(homeOS('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', 5)).toBe('ios') // iPadOS 的桌面 UA
    expect(homeOS('Mozilla/5.0 (Linux; Android 14; Pixel 8)')).toBe('android')
    expect(homeOS('Mozilla/5.0 (Windows NT 10.0; Win64; x64)')).toBe('win')
    expect(homeOS('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')).toBe('mac')
  })
})

describe('pickThemeTokens', () => {
  it('takes the group for the current theme and drops keys outside the design whitelist', () => {
    const appearance = {
      site_name: 'Pandora',
      theme: { tokens: { light: { '--brand': '#b9442b', '--evil': 'red', '--bg': ' ' }, dark: { '--brand': '#e46e52' } }, branding: {} },
      slots: {},
    }
    expect(pickThemeTokens(appearance, 'light')).toEqual([['--brand', '#b9442b']])
    expect(Object.fromEntries(pickThemeTokens(appearance, 'dark'))).toEqual(darkBrandTokens('#b9442b'))
    expect(pickThemeTokens({ site_name: 'Pandora', theme: null, slots: {} }, 'light')).toEqual([])
    expect(pickThemeTokens(undefined, 'dark')).toEqual([])
  })

  it('keeps stored dark tokens when light --brand is missing or invalid', () => {
    const noLightBrand = {
      site_name: 'Pandora',
      theme: { tokens: { light: {}, dark: { '--brand': '#e46e52' } }, branding: {} },
      slots: {},
    }
    expect(pickThemeTokens(noLightBrand, 'dark')).toEqual([['--brand', '#e46e52']])
    const invalidLight = {
      site_name: 'Pandora',
      theme: { tokens: { light: { '--brand': 'red' }, dark: { '--brand': '#e46e52' } }, branding: {} },
      slots: {},
    }
    expect(pickThemeTokens(invalidLight, 'dark')).toEqual([['--brand', '#e46e52']])
  })
})

describe('customerBranding', () => {
  const with_ = (site_name: string, branding: Record<string, string> = {}) => ({ site_name, theme: { tokens: {}, branding }, slots: {} })
  it('keeps the design wordmark for the default site name and follows a switched theme otherwise', () => {
    expect(customerBranding(with_('Pandora'), 'Pandora')).toEqual({ siteName: null, tagline: null })
    expect(customerBranding(undefined, 'Pandora')).toEqual({ siteName: null, tagline: null })
    expect(customerBranding(with_(' 夜海加速 ', { tagline: '一路畅通' }), 'Pandora')).toEqual({ siteName: '夜海加速', tagline: '一路畅通' })
    expect(customerBranding(with_('Pandora', { logo: 'data:image/png;base64,AAAA' }), 'Pandora')).toEqual({ siteName: null, tagline: null })
    // 主题 branding 里残留的 site_name 不起作用
    expect(customerBranding({ site_name: 'Pandora', theme: { tokens: {}, branding: { site_name: '旧名' } as Record<string, string> }, slots: {} } as never, 'Pandora').siteName).toBeNull()
  })

  it('uses the site name the server wrote into the page until v1/appearance arrives, then the API', () => {
    // 接口没回来：入口页里的站点名，不画缺省的 pandora（生产上先闪一下 pandora 再变成站点名）
    expect(customerBranding(undefined, '七七云').siteName).toBe('七七云')
    expect(customerBranding(with_('改过的名字'), '七七云').siteName).toBe('改过的名字')
  })
})

describe('displayName', () => {
  it('prefers display_name, then the email local part', () => {
    expect(displayName({ email: 'zhang.wei@example.net', display_name: '张伟' })).toBe('张伟')
    expect(displayName({ email: 'zhang.wei@example.net', display_name: null })).toBe('zhang.wei')
    expect(displayName(undefined)).toBe('')
  })
})

describe('theme cache', () => {
  function memoryStorage() {
    const data = new Map<string, string>()
    return {
      data,
      getItem: (k: string) => data.get(k) ?? null,
      setItem: (k: string, v: string) => void data.set(k, v),
      removeItem: (k: string) => void data.delete(k),
    }
  }
  // branding.logo 模拟库里残留的旧字段；经 zod 解析后不会出现，这里用断言喂给 writeThemeCache
  const custom = {
    site_name: 'Pandora',
    theme: { tokens: { light: { '--brand': '#b9442b', 'not-a-token': 'red' }, dark: { '--brand': '#e46e52' } }, branding: { logo: 'data:image/png;base64,AAAA' } },
    slots: {},
  } as Appearance

  it('stores only whitelisted colours of both themes, never the logo', () => {
    const storage = memoryStorage()
    writeThemeCache(custom, storage)
    const raw = storage.data.get(APPEARANCE_CACHE_KEY)!
    expect(JSON.parse(raw)).toEqual({ v: 1, light: { '--brand': '#b9442b' }, dark: darkBrandTokens('#b9442b') })
    expect(raw).not.toContain('data:image')
    expect(readThemeCache('dark', storage)).toEqual(Object.entries(darkBrandTokens('#b9442b')!))
  })

  it('clears the cache when the default theme is back in effect', () => {
    const storage = memoryStorage()
    writeThemeCache(custom, storage)
    writeThemeCache({ site_name: 'Pandora', theme: null, slots: {} }, storage)
    expect(storage.data.has(APPEARANCE_CACHE_KEY)).toBe(false)
    expect(themeCacheValue({ site_name: 'Pandora', theme: null, slots: {} })).toBeNull()
  })

  it('reads nothing from a missing, broken or tampered cache', () => {
    const storage = memoryStorage()
    expect(readThemeCache('light', storage)).toEqual([])
    storage.setItem(APPEARANCE_CACHE_KEY, '{')
    expect(readThemeCache('light', storage)).toEqual([])
    storage.setItem(APPEARANCE_CACHE_KEY, JSON.stringify({ v: 1, light: { color: 'red', '--brand': 3, '--bg': '#fff' } }))
    expect(readThemeCache('light', storage)).toEqual([['--bg', '#fff']])
    expect(readThemeCache('light', null)).toEqual([])
  })
})

describe('deviceReport', () => {
  // 照 Go identity/service/device_probe.go 的 deviceKey：不合规的字段会让整条 422，所以整理后必须过这几条
  const GO = {
    platform: /^[A-Za-z0-9 ._()/-]{0,32}$/,
    screen: /^[0-9]{2,5}x[0-9]{2,5}(@[0-9]{1,2}(\.[0-9]{1,2})?)?$/,
    timezone: /^[A-Za-z0-9_+/-]{0,64}$/,
  }
  const passesGo = (r: NonNullable<ReturnType<typeof deviceReport>>) =>
    GO.platform.test(r.platform) && (r.screen === '' || GO.screen.test(r.screen)) && GO.timezone.test(r.timezone) && r.cores >= 0 && r.cores <= 1024

  it('reports a phone the same way in portrait and landscape', () => {
    const portrait = deviceReport({ platform: 'Linux armv81', width: 412, height: 915, dpr: 2.625, cores: 8, timezone: 'Asia/Shanghai' })
    const landscape = deviceReport({ platform: 'Linux armv81', width: 915, height: 412, dpr: 2.625, cores: 8, timezone: 'Asia/Shanghai' })
    expect(portrait).toEqual({ platform: 'Linux armv81', screen: '915x412@2.63', cores: 8, timezone: 'Asia/Shanghai' })
    expect(landscape).toEqual(portrait)
    expect(passesGo(portrait!)).toBe(true)
  })

  it('omits a 1x ratio and keeps desktop values as is', () => {
    expect(deviceReport({ platform: 'Win32', width: 1920, height: 1080, dpr: 1, cores: 16, timezone: 'America/Argentina/Buenos_Aires' })).toEqual({
      platform: 'Win32',
      screen: '1920x1080',
      cores: 16,
      timezone: 'America/Argentina/Buenos_Aires',
    })
  })

  it('blanks or trims fields Go would reject instead of failing the whole report', () => {
    const r = deviceReport({ platform: 'Mac\u00e9Intel;<x>' + 'y'.repeat(40), width: 5, height: 800, dpr: 250, cores: 4096.7, timezone: 'Asia/上海' })
    expect(r).not.toBeNull()
    expect(r!.platform).toBe(('MacIntelx' + 'y'.repeat(40)).slice(0, 32))
    expect(r!.screen).toBe('')
    expect(r!.cores).toBe(1024)
    expect(r!.timezone).toBe('')
    expect(passesGo(r!)).toBe(true)
    expect(deviceReport({ width: 1920, height: 1080, dpr: 100, cores: -2 })).toEqual({ platform: '', screen: '1920x1080', cores: 0, timezone: '' })
  })

  it('sends nothing when no feature is readable', () => {
    expect(deviceReport({ platform: '<>', width: NaN, height: 600, cores: NaN, timezone: '' })).toBeNull()
  })
})
