import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import type { ConfigEnv, UserConfig } from 'vite'
import { describe, expect, it } from 'vitest'
import { THEME_STORAGE_KEY } from '../src/core/theme'
import { sessionHintKey } from '../src/core/token'
import { COLOR_TOKENS } from '../src/styles/design-tokens'
import viteConfig, { themeBootFileName } from '../vite.config'

const source = readFileSync(new URL('../src/core/theme-boot.js', import.meta.url), 'utf8')
// appearance.ts 依赖 React 与运行时，这个（node 侧的）测试不 import 它，按源码文本核对键名
const appearanceSource = readFileSync(new URL('../src/customer/appearance.ts', import.meta.url), 'utf8')
const APPEARANCE_CACHE_KEY = 'pandora-customer-appearance'

function run(
  getItem: (key: string) => string | null,
  app = 'customer',
  loc: { hash?: string; search?: string } = {},
) {
  const attrs: Record<string, string> = { 'data-app': app }
  const props: Record<string, string> = {}
  runInNewContext(source, {
    window: {
      localStorage: { getItem },
      location: { hash: loc.hash ?? '', search: loc.search ?? '' },
    },
    document: {
      documentElement: {
        setAttribute: (k: string, v: string) => (attrs[k] = v),
        getAttribute: (k: string) => attrs[k] ?? null,
        style: { setProperty: (k: string, v: string) => (props[k] = v) },
      },
    },
  })
  return { theme: attrs['data-theme'], props, home: attrs['data-home'] }
}

/** 只看写了哪个密度：存储可读或抛错两种情况 */
function densityFor(app: string, getItem: (key: string) => string | null): string | undefined {
  const attrs: Record<string, string> = { 'data-app': app }
  runInNewContext(source, {
    window: { localStorage: { getItem }, location: { hash: '', search: '' } },
    document: {
      documentElement: {
        setAttribute: (k: string, v: string) => (attrs[k] = v),
        getAttribute: (k: string) => attrs[k] ?? null,
        style: { setProperty: () => undefined },
      },
    },
  })
  return attrs['data-density']
}

function boot(getItem: (key: string) => string | null): string | undefined {
  return run(getItem).theme
}

describe('theme-boot.js', () => {
  it('reads the same storage key as theme.ts', () => {
    expect(source).toContain(`'${THEME_STORAGE_KEY}'`)
  })

  it.each([
    ['customer', 'comfortable'],
    ['admin', 'compact'],
  ])('writes the density for the %s entry before first paint', (app, density) => {
    expect(densityFor(app, () => null)).toBe(density)
    // 存储读不了也照样写：没有密度就没有字号与尺寸令牌
    expect(
      densityFor(app, () => {
        throw new Error('SecurityError')
      }),
    ).toBe(density)
  })

  it('applies the stored dark theme', () => {
    expect(boot((k) => (k === THEME_STORAGE_KEY ? 'dark' : null))).toBe('dark')
  })

  it.each([null, 'light', 'Dark', 'purple', ''])('falls back to light for %j', (stored) => {
    expect(boot(() => stored)).toBe('light')
  })

  it('falls back to light when storage throws', () => {
    expect(
      boot(() => {
        throw new Error('SecurityError')
      }),
    ).toBe('light')
  })
})

describe('theme-boot.js cached customer theme', () => {
  // 与 appearance.ts 的 themeCacheValue 同形：{ v: 1, light, dark }（那边的单测核对它写出的形状）
  const cache = JSON.stringify({ v: 1, light: { '--brand': '#b9442b', '--bg': '#fffaf0' }, dark: { '--brand': '#e46e52' } })
  const storage = (theme: string | null, appearance: string | null) => (key: string) =>
    key === THEME_STORAGE_KEY ? theme : key === APPEARANCE_CACHE_KEY ? appearance : null

  it('reads the same cache key appearance.ts writes', () => {
    expect(appearanceSource).toContain(`APPEARANCE_CACHE_KEY = '${APPEARANCE_CACHE_KEY}'`)
    expect(source).toContain(`'${APPEARANCE_CACHE_KEY}'`)
  })

  it('applies the cached colours of the current theme before the first frame', () => {
    const { props } = run(storage(null, cache))
    expect(props).toEqual({ '--brand': '#b9442b', '--bg': '#fffaf0' })
    const dark = run(storage('dark', cache))
    expect(dark).toEqual({ theme: 'dark', props: { '--brand': '#e46e52' }, home: undefined })
  })

  it('never paints the customer colours onto the admin console (same origin, same storage)', () => {
    expect(run(storage(null, cache), 'admin').props).toEqual({})
  })

  it('ignores broken, foreign-shaped or hostile cache entries', () => {
    for (const bad of ['{', 'null', '[]', '{"v":2,"light":{"--brand":"red"}}', '{"v":1,"light":"red"}']) {
      const { theme, props } = run(storage(null, bad))
      expect({ theme, props }).toEqual({ theme: 'light', props: {} })
    }
    const hostile = JSON.stringify({ v: 1, light: { color: 'red', '--Brand': 'red', '--ok': 'x'.repeat(201), '--fine': 'blue', '--n': 3 } })
    expect(run(storage(null, hostile)).props).toEqual({ '--fine': 'blue' })
  })

  it('accepts every themeable token name', () => {
    for (const { name } of COLOR_TOKENS) expect(name).toMatch(/^--[a-z0-9-]+$/)
  })
})

describe('theme-boot.js customer home', () => {
  const customerKey = sessionHintKey('customer')
  const withHint = (value: string | null) => (key: string) => (key === customerKey ? value : null)

  it('reads the same customer session hint key as token.ts', () => {
    expect(source).toContain(`'${customerKey}'`)
  })

  it.each(['', '#', '#/', '#/?x=1'] as const)('customer without token and empty hash %j leaves home unset', (hash) => {
    expect(run(withHint(null), 'customer', { hash }).home).toBeUndefined()
  })

  it('customer with the session hint sets data-home off', () => {
    expect(run(withHint('1'), 'customer').home).toBe('off')
  })

  it('a hint value other than "1" does not count', () => {
    expect(run(withHint('x'), 'customer').home).toBeUndefined()
  })

  it('never reads the old token keys', () => {
    expect(source).not.toContain('pandora-customer-token')
    expect(source).not.toContain('pandora-admin-token')
  })

  it.each(['#/login', '#/register', '#/subs'] as const)('customer with hash %s sets data-home off', (hash) => {
    expect(run(withHint(null), 'customer', { hash }).home).toBe('off')
  })

  it('customer with invite query sets data-home off', () => {
    expect(run(withHint(null), 'customer', { search: '?invite=ABC' }).home).toBe('off')
  })

  it('admin entry does not set data-home even with the hint and hash', () => {
    expect(run(withHint('1'), 'admin', { hash: '#/login' }).home).toBeUndefined()
  })

  it('still hides home by the address when storage throws; theme stays light', () => {
    const throwing = () => {
      throw new Error('SecurityError')
    }
    expect(run(throwing, 'customer', { hash: '#/login' })).toMatchObject({ theme: 'light', home: 'off' })
    expect(run(throwing, 'customer').home).toBeUndefined()
  })
})

describe('theme-boot.js early refresh', () => {
  // 只跑脚本、记下发了什么：fetch 与 navigator.locks 都是替身
  function boot(
    app: 'customer' | 'admin',
    opts: { hint?: string | null; hash?: string; locks?: boolean; fetch?: boolean; channel?: boolean } = {},
  ) {
    const calls: { url: string; init: RequestInit }[] = []
    const lockNames: string[] = []
    const response = Promise.resolve('RESPONSE')
    const channels: { name: string; listeners: (() => void)[] }[] = []
    const storageListeners: ((e: { key: string | null }) => void)[] = []
    const win: Record<string, unknown> = {
      addEventListener: (type: string, fn: (e: { key: string | null }) => void) => type === 'storage' && storageListeners.push(fn),
      localStorage: { getItem: (k: string) => (k === sessionHintKey(app) ? (opts.hint === undefined ? '1' : opts.hint) : null) },
      location: { hash: opts.hash ?? '', search: '' },
      navigator: opts.locks === false ? {} : { locks: { request: (name: string, cb: () => unknown) => (lockNames.push(name), Promise.resolve(cb())) } },
    }
    if (opts.fetch !== false) win.fetch = (url: string, init: RequestInit) => (calls.push({ url, init }), response)
    if (opts.channel !== false) {
      win.BroadcastChannel = function (this: unknown, name: string) {
        const ch = { name, listeners: [] as (() => void)[] }
        channels.push(ch)
        return { addEventListener: (_t: string, fn: () => void) => ch.listeners.push(fn) }
      }
    }
    runInNewContext(source, {
      window: win,
      Object,
      document: { documentElement: { setAttribute: () => undefined, getAttribute: (k: string) => (k === 'data-app' ? app : null), style: { setProperty: () => undefined } } },
    })
    const stale = () => (win.__pandoraBootRefreshStale as () => boolean)()
    return { calls, lockNames, pending: win.__pandoraBootRefresh, channels, storageListeners, stale }
  }

  // 发出之后别的标签页登录或退出：响应可能是上一个人的（core/api.ts 据此丢掉重换）
  it.each(['customer', 'admin'] as const)('%s marks the early refresh stale on any auth broadcast after it was sent', (app) => {
    const r = boot(app)
    expect(r.channels.map((c) => c.name)).toEqual([`pandora-${app}-auth`])
    expect(r.stale()).toBe(false)
    r.channels[0]!.listeners.forEach((fn) => fn())
    expect(r.stale()).toBe(true)
  })

  it('falls back to the session hint storage event without BroadcastChannel, ignoring other keys', () => {
    const r = boot('customer', { channel: false })
    r.storageListeners.forEach((fn) => fn({ key: 'pandora-theme' }))
    expect(r.stale()).toBe(false)
    r.storageListeners.forEach((fn) => fn({ key: sessionHintKey('customer') }))
    expect(r.stale()).toBe(true)
  })

  it.each([
    ['customer', 'v1/auth/refresh?preload=subscriptions'],
    ['admin', 'v1/auth/refresh'],
  ] as const)('%s with the session hint posts %s under the same lock as api.ts', async (app, url) => {
    const { calls, lockNames, pending } = boot(app)
    expect(calls).toEqual([
      { url, init: { method: 'POST', headers: { Accept: 'application/json' }, credentials: 'same-origin', cache: 'no-store' } },
    ])
    expect(lockNames).toEqual([`pandora-${app}-refresh`])
    await expect(pending).resolves.toBe('RESPONSE')
  })

  // 落在「我的套餐」的冷启动要套餐正文，落在订单页的要待支付单：别的页面用不上，白占一次查库
  it.each([
    ['', 'subscriptions'],
    ['#/', 'subscriptions'],
    ['#/subs', 'subscriptions'],
    ['#/subs?x=1', 'subscriptions'],
    ['#/orders', 'pending_orders'],
    ['#/orders?status=paid', 'pending_orders'],
    ['#/orders/abc?paid=1', 'pending_orders'],
    ['#/ordersx', null],
    ['#/plans', null],
    ['#/subs/abc', null],
    ['#/wallet', null],
  ])('customer at %j asks for the %s preload', (hash, preload) => {
    expect(boot('customer', { hash }).calls[0]?.url).toBe(preload ? `v1/auth/refresh?preload=${preload}` : 'v1/auth/refresh')
  })

  it.each(['#/subs', '#/orders'])('admin never asks for a preload, even on %s', (hash) => {
    expect(boot('admin', { hash }).calls[0]?.url).toBe('v1/auth/refresh')
  })

  it('sends without navigator.locks too', () => {
    expect(boot('customer', { locks: false }).calls).toHaveLength(1)
  })

  it.each([null, 'x'])('does nothing without a real session hint (%j): anonymous visitors spend no refresh quota', (hint) => {
    const { calls, pending } = boot('customer', { hint })
    expect(calls).toEqual([])
    expect(pending).toBeUndefined()
  })

  it.each(['#/quick-login/abc', '#/mail-login/abc?x=1'])('does nothing when the address carries a login token (%s)', (hash) => {
    expect(boot('customer', { hash }).calls).toEqual([])
  })

  it('does nothing without fetch', () => {
    expect(boot('customer', { fetch: false }).pending).toBeUndefined()
  })
})

// N1 改名前的旧键（改名前的版本写的）。搬迁代码与这组用例 2027-01-29 起一起删（到期由 Amp 一次性日程提醒）
describe('theme-boot.js moves the pre-rename customer keys', () => {
  const OLD_SESSION = 'pandora-portal-session'
  const OLD_APPEARANCE = 'pandora-portal-appearance'
  const cache = JSON.stringify({ v: 1, light: { '--brand': '#123456' }, dark: {} })

  function boot(seed: Record<string, string>, app: 'customer' | 'admin' = 'customer') {
    const store = new Map(Object.entries(seed))
    const attrs: Record<string, string> = { 'data-app': app }
    const props: Record<string, string> = {}
    const calls: string[] = []
    runInNewContext(source, {
      window: {
        localStorage: {
          getItem: (k: string) => store.get(k) ?? null,
          setItem: (k: string, v: string) => void store.set(k, v),
          removeItem: (k: string) => void store.delete(k),
        },
        location: { hash: '', search: '' },
        fetch: (url: string) => (calls.push(url), Promise.resolve('RESPONSE')),
      },
      Object,
      document: {
        documentElement: {
          setAttribute: (k: string, v: string) => (attrs[k] = v),
          getAttribute: (k: string) => attrs[k] ?? null,
          style: { setProperty: (k: string, v: string) => (props[k] = v) },
        },
      },
    })
    return { store: Object.fromEntries(store), home: attrs['data-home'], props, calls }
  }

  it('moves an old login flag and cache, then uses them in the same run (no logout, no flash of the home page)', () => {
    const r = boot({ [OLD_SESSION]: '1', [OLD_APPEARANCE]: cache })
    expect(r.store).toEqual({ [sessionHintKey('customer')]: '1', [APPEARANCE_CACHE_KEY]: cache })
    expect(r.home).toBe('off')
    expect(r.calls).toEqual(['v1/auth/refresh?preload=subscriptions'])
    expect(r.props).toEqual({ '--brand': '#123456' })
  })

  it('keeps the new value when both exist and still drops the old key', () => {
    const r = boot({ [OLD_SESSION]: 'stale', [sessionHintKey('customer')]: '1', [OLD_APPEARANCE]: 'old', [APPEARANCE_CACHE_KEY]: cache })
    expect(r.store).toEqual({ [sessionHintKey('customer')]: '1', [APPEARANCE_CACHE_KEY]: cache })
  })

  it('also moves when the admin console is opened first (same origin, same storage), without touching admin keys', () => {
    const r = boot({ [OLD_SESSION]: '1', 'pandora-admin-session': '1' }, 'admin')
    expect(r.store).toEqual({ [sessionHintKey('customer')]: '1', 'pandora-admin-session': '1' })
  })

  it('does nothing for visitors that never logged in', () => {
    const r = boot({})
    expect(r).toMatchObject({ store: {}, home: undefined, calls: [] })
  })
})

describe('vite config', () => {
  const config = viteConfig as (env: ConfigEnv) => UserConfig

  it('refuses unknown modes', () => {
    expect(() => config({ mode: 'production', command: 'build' })).toThrow(/unknown mode/)
  })

  it.each(['import', 'redeem'])('builds the %s page into the customer output as one self-contained file, never serves it alone', (mode) => {
    // 用户端构建会清空 dist/customer，单页必须接在它后面、不清空；导入页在订阅域名、兑换页由面板直接下发，引不到 /assets/，所以全部内联
    expect(() => config({ mode, command: 'serve' })).toThrow(/only builds/)
    const build = config({ mode, command: 'build' })
    expect(build.build).toMatchObject({ emptyOutDir: false, cssCodeSplit: false })
    expect(build.build?.outDir).toMatch(/dist\/customer$/)
    const names = (build.plugins ?? []).flat().map((p) => (p && typeof p === 'object' && 'name' in p ? p.name : ''))
    expect(names).toContain('pandora-inline-single-page')
    expect(names).not.toContain('pandora-mock-api')
  })

  it('emits the boot script under assets/ with a content hash', () => {
    expect(themeBootFileName).toMatch(/^assets\/theme-boot-[0-9a-f]{8}\.js$/)
  })

  it('never inlines assets (font-src and img-src do not allow every data: use)', () => {
    expect(config({ mode: 'customer', command: 'build' }).build?.assetsInlineLimit).toBe(0)
  })

  it('mounts the dev mock API only while serving, never in a build', () => {
    const names = (env: ConfigEnv) => (config(env).plugins ?? []).flat().map((p) => (p && typeof p === 'object' && 'name' in p ? p.name : null))
    expect(names({ mode: 'admin', command: 'serve' })).toContain('pandora-mock-api')
    expect(names({ mode: 'customer', command: 'serve' })).toContain('pandora-mock-api')
    expect(names({ mode: 'admin', command: 'build' })).not.toContain('pandora-mock-api')
    expect(names({ mode: 'customer', command: 'build' })).not.toContain('pandora-mock-api')
  })

  it('renders the Go home fragment only for the customer dev server with PANDORA_DEV_HOME=1, never in a build', () => {
    const names = (env: ConfigEnv) => (config(env).plugins ?? []).flat().map((p) => (p && typeof p === 'object' && 'name' in p ? p.name : null))
    const saved = process.env.PANDORA_DEV_HOME
    try {
      delete process.env.PANDORA_DEV_HOME
      expect(names({ mode: 'customer', command: 'serve' })).not.toContain('pandora-dev-home')
      process.env.PANDORA_DEV_HOME = '1'
      expect(names({ mode: 'customer', command: 'serve' })).toContain('pandora-dev-home')
      expect(names({ mode: 'admin', command: 'serve' })).not.toContain('pandora-dev-home')
      expect(names({ mode: 'customer', command: 'build' })).not.toContain('pandora-dev-home')
    } finally {
      if (saved === undefined) delete process.env.PANDORA_DEV_HOME
      else process.env.PANDORA_DEV_HOME = saved
    }
  })

  it('forwards browser console logs only while serving, never in a build', () => {
    const names = (env: ConfigEnv) => (config(env).plugins ?? []).flat().map((p) => (p && typeof p === 'object' && 'name' in p ? p.name : null))
    for (const mode of ['admin', 'customer'] as const) {
      expect(names({ mode, command: 'serve' })).toContain('pandora-browser-log')
      expect(names({ mode, command: 'build' })).not.toContain('pandora-browser-log')
    }
  })

  // vite 8 在环境里有 AI_AGENT 时自己也把浏览器 console.error / warn 原样打进它的输出（不经打码）；有了上面的转发就关掉它
  it('turns off vite\'s own unredacted console forwarding, with and without the real panel', () => {
    const saved = process.env.PANDORA_API
    try {
      for (const api of [undefined, 'http://127.0.0.1:1']) {
        if (api === undefined) delete process.env.PANDORA_API
        else process.env.PANDORA_API = api
        for (const mode of ['admin', 'customer'] as const) {
          expect(config({ mode, command: 'serve' }).server?.forwardConsole, `${mode} PANDORA_API=${api}`).toBe(false)
        }
      }
    } finally {
      if (saved === undefined) delete process.env.PANDORA_API
      else process.env.PANDORA_API = saved
    }
  })
})
