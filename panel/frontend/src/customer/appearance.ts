import { useEffect } from 'react'
import { useTheme, type Theme } from '../core/theme'
import { darkBrandTokens } from '../styles/brand-palette'
import { COLOR_TOKENS } from '../styles/design-tokens'
import { useAppearance, type Appearance } from './queries'
import { skinOf } from './skin'

// ---------------------------------------------------------------------------
// 后台可以新建主题并切换生效的那一套（推翻了 5.A「只保留默认主题」）：用户端每次加载取生效主题，
// 内置默认主题（森林绿）的值与 tokens.css 相同，换成别的主题时这里写进去的就是那套颜色，刷新页面即生效。
// 走 CSSOM 而不是注入 <style>：CSP 的 style-src 没有 unsafe-inline。
// 深色组跟品牌色走的 9 个令牌按浅色品牌色现算（styles/brand-palette.ts，与后台保存时同一函数），库里存的旧深色值不再起作用。
// ---------------------------------------------------------------------------
export const THEMEABLE_TOKENS: ReadonlySet<string> = new Set(COLOR_TOKENS.map((t) => t.name))

// 内置默认主题（森林绿）的值：与 tokens.css 相同。classic 之外的界面（顶栏、Vitayr、aurora）各自带一套颜色
// （skins/*/skin.css），可默认主题会把整套森林绿原样下发，写成行内样式就盖掉皮肤的颜色；所以界面不是 classic 时，
// 与默认值相同的令牌当作「管理员没改过」跳过不写，只写改过的——后台自定义的颜色照样优先（2026-11-09）。
const normalizeValue = (v: string) => v.trim().toLowerCase().replace(/\s+/g, ' ')
const isDefaultValue = (theme: Theme, name: string, value: string) => {
  const t = COLOR_TOKENS.find((x) => x.name === name)
  return !!t && normalizeValue(t[theme]) === normalizeValue(value)
}

export function pickThemeTokens(appearance: Appearance | undefined, theme: Theme): Array<[string, string]> {
  const skinned = skinOf(appearance) !== 'classic'
  const group = { ...(appearance?.theme?.tokens?.[theme] ?? {}) }
  if (theme === 'dark') {
    const lightBrand = appearance?.theme?.tokens?.light?.['--brand']?.trim()
    if (lightBrand && !(skinned && isDefaultValue('light', '--brand', lightBrand))) {
      const derived = darkBrandTokens(lightBrand)
      if (derived) Object.assign(group, derived)
    }
  }
  return Object.entries(group).filter(
    ([name, value]) => THEMEABLE_TOKENS.has(name) && value.trim() !== '' && !(skinned && isDefaultValue(theme, name, value)),
  )
}

// ---------------------------------------------------------------------------
// 站点品牌：站点名取系统设置（GET v1/appearance 顶层 site_name），标语取生效主题的 branding。
// 站点名是默认的 Pandora 时返回 siteName = null，外框照旧画设计稿的 pandora 字标。
// ---------------------------------------------------------------------------
export interface CustomerBranding {
  siteName: string | null
  tagline: string | null
}

export function customerBranding(appearance: Appearance | undefined): CustomerBranding {
  const b = appearance?.theme?.branding ?? {}
  const name = appearance?.site_name?.trim() || null
  return { siteName: name && name !== 'Pandora' ? name : null, tagline: b.tagline?.trim() || null }
}

// ---------------------------------------------------------------------------
// 生效主题的本地缓存：theme-boot.js 在首帧前按它把颜色写到 <html>，自定义主题的站点
// 不再每次打开先画默认色、等 v1/appearance 回来再换色。键名与形状两边要一致
// （守卫：tests/theme-boot.test.ts）。只存颜色
// ---------------------------------------------------------------------------
export const APPEARANCE_CACHE_KEY = 'pandora-customer-appearance'

interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

function defaultStorage(): StorageLike | null {
  try {
    return window.localStorage
  } catch {
    return null
  }
}

/** 要缓存的值：两套明暗颜色；默认主题（没有可写的颜色）返回 null，表示清掉缓存。 */
export function themeCacheValue(appearance: Appearance | undefined): string | null {
  const light = Object.fromEntries(pickThemeTokens(appearance, 'light'))
  const dark = Object.fromEntries(pickThemeTokens(appearance, 'dark'))
  if (Object.keys(light).length === 0 && Object.keys(dark).length === 0) return null
  return JSON.stringify({ v: 1, light, dark })
}

export function writeThemeCache(appearance: Appearance | undefined, storage: StorageLike | null = defaultStorage()): void {
  const value = themeCacheValue(appearance)
  try {
    if (value === null) storage?.removeItem(APPEARANCE_CACHE_KEY)
    else storage?.setItem(APPEARANCE_CACHE_KEY, value)
  } catch {
    // 存不进去：下次打开照旧先画默认色
  }
}

/** 读缓存里某一档的颜色，只留白名单里的键（与首帧前 theme-boot 写上去的一致）。 */
export function readThemeCache(theme: Theme, storage: StorageLike | null = defaultStorage()): Array<[string, string]> {
  try {
    const cached: unknown = JSON.parse(storage?.getItem(APPEARANCE_CACHE_KEY) ?? 'null')
    if (!cached || typeof cached !== 'object' || (cached as { v?: unknown }).v !== 1) return []
    const group = (cached as Record<string, unknown>)[theme]
    if (!group || typeof group !== 'object') return []
    return Object.entries(group as Record<string, unknown>).filter(
      (entry): entry is [string, string] => THEMEABLE_TOKENS.has(entry[0]) && typeof entry[1] === 'string' && entry[1].trim() !== '',
    )
  } catch {
    return []
  }
}

export function useAppearanceTheme(): void {
  const { data } = useAppearance()
  const theme = useTheme()

  useEffect(() => {
    const root = document.documentElement
    // 接口回来前沿用缓存（随明暗切换跟着换档），回来后以接口为准。theme-boot 按缓存写过的颜色
    // 不归这里管，先把白名单里这次不写的清掉，免得主题换回默认后残留旧色
    const entries = data ? pickThemeTokens(data, theme) : readThemeCache(theme)
    const writing = new Set(entries.map(([name]) => name))
    THEMEABLE_TOKENS.forEach((name) => {
      if (!writing.has(name)) root.style.removeProperty(name)
    })
    entries.forEach(([name, value]) => root.style.setProperty(name, value))
    return () => entries.forEach(([name]) => root.style.removeProperty(name))
  }, [data, theme])

  useEffect(() => {
    if (data) writeThemeCache(data)
  }, [data])

  const siteName = data?.site_name?.trim()
  useEffect(() => {
    if (siteName) document.title = siteName
  }, [siteName])
}
