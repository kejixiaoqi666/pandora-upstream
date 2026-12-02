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
const appearanceSource = readFileSync(new URL('../src/portal/appearance.ts', import.meta.url), 'utf8')
const APPEARANCE_CACHE_KEY = 'pandora-portal-appearance'

function run(
  getItem: (key: string) => string | null,
  app = 'portal',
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
  return { theme: attrs['data-theme'], props, home: attrs['data-home'], skin: attrs['data-skin'] }
}

function boot(getItem: (key: string) => string | null): string | undefined {
  return run(getItem).theme
}

describe('theme-boot.js', () => {
  it('reads the same storage key as theme.ts', () => {
    expect(source).toContain(`'${THEME_STORAGE_KEY}'`)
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

describe('theme-boot.js cached portal theme', () => {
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
    expect(dark).toEqual({ theme: 'dark', props: { '--brand': '#e46e52' }, home: undefined, skin: undefined })
  })

  it('never paints the portal colours onto the admin console (same origin, same storage)', () => {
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

describe('theme-boot.js cached portal skin', () => {
  // 与 portal/skin.ts 的 SKIN_STORAGE_KEY 同键（那边的 xss-sinks 守卫核对只存四个固定值）
  const SKIN_KEY = 'pandora-portal-skin'
  const storage = (skin: string | null, theme: string | null = null) => (key: string) =>
    key === SKIN_KEY ? skin : key === THEME_STORAGE_KEY ? theme : null

  it('reads the same cache key skin.ts writes', () => {
    expect(readFileSync(new URL('../src/portal/skin.ts', import.meta.url), 'utf8')).toContain(`SKIN_STORAGE_KEY = '${SKIN_KEY}'`)
    expect(source).toContain(`'${SKIN_KEY}'`)
  })

  it.each(['capsule', 'vitayr', 'aurora'])('writes the cached skin %s before the first frame', (skin) => {
    expect(run(storage(skin)).skin).toBe(skin)
  })

  it.each([null, 'classic', 'Aurora', 'neon', ''])('leaves data-skin unset for %j', (skin) => {
    expect(run(storage(skin)).skin).toBeUndefined()
  })

  it('never applies the portal skin to the admin console', () => {
    expect(run(storage('aurora'), 'admin')).toMatchObject({ theme: 'light', skin: undefined })
  })

  it('aurora defaults to dark only while the user has not picked a theme', () => {
    expect(run(storage('aurora')).theme).toBe('dark')
    expect(run(storage('aurora', 'light')).theme).toBe('light')
    expect(run(storage('aurora', 'dark')).theme).toBe('dark')
    expect(run(storage('vitayr')).theme).toBe('light')
  })
})

describe('theme-boot.js portal home', () => {
  const portalKey = sessionHintKey('portal')
  const withHint = (value: string | null) => (key: string) => (key === portalKey ? value : null)

  it('reads the same portal session hint key as token.ts', () => {
    expect(source).toContain(`'${portalKey}'`)
  })

  it.each(['', '#', '#/', '#/?x=1'] as const)('portal without token and empty hash %j leaves home unset', (hash) => {
    expect(run(withHint(null), 'portal', { hash }).home).toBeUndefined()
  })

  it('portal with the session hint sets data-home off', () => {
    expect(run(withHint('1'), 'portal').home).toBe('off')
  })

  it('a hint value other than "1" does not count', () => {
    expect(run(withHint('x'), 'portal').home).toBeUndefined()
  })

  it('never reads the old token keys', () => {
    expect(source).not.toContain('pandora-portal-token')
    expect(source).not.toContain('pandora-admin-token')
  })

  it.each(['#/login', '#/register', '#/subs'] as const)('portal with hash %s sets data-home off', (hash) => {
    expect(run(withHint(null), 'portal', { hash }).home).toBe('off')
  })

  it('portal with invite query sets data-home off', () => {
    expect(run(withHint(null), 'portal', { search: '?invite=ABC' }).home).toBe('off')
  })

  it('admin entry does not set data-home even with the hint and hash', () => {
    expect(run(withHint('1'), 'admin', { hash: '#/login' }).home).toBeUndefined()
  })

  it('still hides home by the address when storage throws; theme stays light', () => {
    const throwing = () => {
      throw new Error('SecurityError')
    }
    expect(run(throwing, 'portal', { hash: '#/login' })).toMatchObject({ theme: 'light', home: 'off' })
    expect(run(throwing, 'portal').home).toBeUndefined()
  })
})

describe('theme-boot.js early refresh', () => {
  // 只跑脚本、记下发了什么：fetch 与 navigator.locks 都是替身
  function boot(app: 'portal' | 'admin', opts: { hint?: string | null; hash?: string; locks?: boolean; fetch?: boolean } = {}) {
    const calls: { url: string; init: RequestInit }[] = []
    const lockNames: string[] = []
    const response = Promise.resolve('RESPONSE')
    const win: Record<string, unknown> = {
      localStorage: { getItem: (k: string) => (k === sessionHintKey(app) ? (opts.hint === undefined ? '1' : opts.hint) : null) },
      location: { hash: opts.hash ?? '', search: '' },
      navigator: opts.locks === false ? {} : { locks: { request: (name: string, cb: () => unknown) => (lockNames.push(name), Promise.resolve(cb())) } },
    }
    if (opts.fetch !== false) win.fetch = (url: string, init: RequestInit) => (calls.push({ url, init }), response)
    runInNewContext(source, {
      window: win,
      Object,
      document: { documentElement: { setAttribute: () => undefined, getAttribute: (k: string) => (k === 'data-app' ? app : null), style: { setProperty: () => undefined } } },
    })
    return { calls, lockNames, pending: win.__pandoraBootRefresh }
  }

  it.each(['portal', 'admin'] as const)('%s with the session hint posts v1/auth/refresh under the same lock as api.ts', async (app) => {
    const { calls, lockNames, pending } = boot(app)
    expect(calls).toEqual([
      { url: 'v1/auth/refresh', init: { method: 'POST', headers: { Accept: 'application/json' }, credentials: 'same-origin', cache: 'no-store' } },
    ])
    expect(lockNames).toEqual([`pandora-${app}-refresh`])
    await expect(pending).resolves.toBe('RESPONSE')
  })

  it('sends without navigator.locks too', () => {
    expect(boot('portal', { locks: false }).calls).toHaveLength(1)
  })

  it.each([null, 'x'])('does nothing without a real session hint (%j): anonymous visitors spend no refresh quota', (hint) => {
    const { calls, pending } = boot('portal', { hint })
    expect(calls).toEqual([])
    expect(pending).toBeUndefined()
  })

  it.each(['#/quick-login/abc', '#/mail-login/abc?x=1'])('does nothing when the address carries a login token (%s)', (hash) => {
    expect(boot('portal', { hash }).calls).toEqual([])
  })

  it('does nothing without fetch', () => {
    expect(boot('portal', { fetch: false }).pending).toBeUndefined()
  })
})

describe('vite config', () => {
  const config = viteConfig as (env: ConfigEnv) => UserConfig

  it('refuses to build the dev-only showcase', () => {
    expect(() => config({ mode: 'showcase', command: 'build' })).toThrow(/dev-only/)
    expect(() => config({ mode: 'showcase', command: 'serve' })).not.toThrow()
  })

  it('refuses unknown modes', () => {
    expect(() => config({ mode: 'production', command: 'build' })).toThrow(/unknown mode/)
  })

  it('emits the boot script under assets/ with a content hash', () => {
    expect(themeBootFileName).toMatch(/^assets\/theme-boot-[0-9a-f]{8}\.js$/)
  })

  it('never inlines assets (font-src and img-src do not allow every data: use)', () => {
    expect(config({ mode: 'portal', command: 'build' }).build?.assetsInlineLimit).toBe(0)
  })

  it('mounts the dev mock API only while serving, never in a build', () => {
    const names = (env: ConfigEnv) => (config(env).plugins ?? []).flat().map((p) => (p && typeof p === 'object' && 'name' in p ? p.name : null))
    expect(names({ mode: 'admin', command: 'serve' })).toContain('pandora-mock-api')
    expect(names({ mode: 'portal', command: 'serve' })).toContain('pandora-mock-api')
    expect(names({ mode: 'admin', command: 'build' })).not.toContain('pandora-mock-api')
    expect(names({ mode: 'portal', command: 'build' })).not.toContain('pandora-mock-api')
  })
})
