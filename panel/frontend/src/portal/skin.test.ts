import { describe, expect, it } from 'vitest'
import { applySkinAttribute, readCachedSkin, SKIN_STORAGE_KEY, skinOf, writeCachedSkin } from './skin'
import { navOwner } from './skins/capsule/Shell'
import type { Appearance } from './queries'

const appearance = (skin?: 'classic' | 'capsule' | 'vitayr' | 'aurora'): Appearance => ({ site_name: 'x', theme: { skin, tokens: {}, branding: {} }, slots: {} })

function memoryStorage(initial: Record<string, string> = {}) {
  const data = new Map(Object.entries(initial))
  return {
    getItem: (k: string) => data.get(k) ?? null,
    setItem: (k: string, v: string) => void data.set(k, v),
    removeItem: (k: string) => void data.delete(k),
  }
}

describe('用户端界面', () => {
  it('接口没写或不认识的界面按 classic', () => {
    expect(skinOf(undefined)).toBe('classic')
    expect(skinOf({ site_name: 'x', theme: null, slots: {} })).toBe('classic')
    expect(skinOf(appearance())).toBe('classic')
    expect(skinOf(appearance('capsule'))).toBe('capsule')
    expect(skinOf(appearance('vitayr'))).toBe('vitayr')
    expect(skinOf(appearance('aurora'))).toBe('aurora')
  })

  it('缓存只认四个固定值，被改过的按没有', () => {
    expect(readCachedSkin(memoryStorage())).toBeNull()
    expect(readCachedSkin(memoryStorage({ [SKIN_STORAGE_KEY]: 'capsule' }))).toBe('capsule')
    expect(readCachedSkin(memoryStorage({ [SKIN_STORAGE_KEY]: 'aurora' }))).toBe('aurora')
    expect(readCachedSkin(memoryStorage({ [SKIN_STORAGE_KEY]: 'Vitayr' }))).toBeNull()
    expect(readCachedSkin(memoryStorage({ [SKIN_STORAGE_KEY]: '<script>' }))).toBeNull()
    const s = memoryStorage()
    writeCachedSkin('classic', s)
    expect(s.getItem(SKIN_STORAGE_KEY)).toBe('classic')
    expect(readCachedSkin(null)).toBeNull()
  })

  it('classic 不写 data-skin，示例云写，切回来会清掉', () => {
    const attrs = new Map<string, string>()
    const root = {
      setAttribute: (k: string, v: string) => void attrs.set(k, v),
      removeAttribute: (k: string) => void attrs.delete(k),
      hasAttribute: (k: string) => attrs.has(k),
      getAttribute: (k: string) => attrs.get(k) ?? null,
    } as unknown as HTMLElement
    applySkinAttribute('capsule', root)
    expect(root.getAttribute('data-skin')).toBe('capsule')
    applySkinAttribute('classic', root)
    expect(root.hasAttribute('data-skin')).toBe(false)
  })

  it('胶囊导航高亮：确认页算商店，订单、钱包、消息、工单、账号安全都收在更多', () => {
    expect(navOwner('checkout')).toBe('plans')
    for (const page of ['orders', 'wallet', 'messages', 'tickets', 'account', 'me'] as const) expect(navOwner(page)).toBe('me')
    for (const page of ['subs', 'plans', 'referral', 'help'] as const) expect(navOwner(page)).toBe(page)
  })
})
