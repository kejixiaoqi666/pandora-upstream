import { useEffect } from 'react'
import { hasStoredTheme, presetTheme } from '../core/theme'
import { useAppearance, type Appearance } from './queries'
// 三套界面的角色令牌覆盖随主样式表一起下发（共约 6KB，CSS 预算余量大；都只在对应的 <html data-skin> 下生效）：
// 不再按界面动态 import——三个分包的加载桩会把首屏 JS 顶过预算，而且 CSS 晚到会让登录页先画一遍缺省色再换色
import './skins/capsule/skin.css'
import './skins/vitayr/skin.css'
import './skins/aurora/skin.css'

// ---------------------------------------------------------------------------
// 用户端界面（skin）：生效主题带一个 skin，决定外框与各页用哪套外观。
// classic 是现有界面；capsule 是胶囊主题（顶部导航外框）；vitayr、aurora 是照 Xboard 同名主题做的
// 两套（共用 skins/sidebar 的左侧栏 + 顶栏外框，各自一份 skin.css 定颜色与圆角，aurora 默认深色）。
// 真相在 <html data-skin> 上：样式只看它；classic 不写这个属性，现有样式一条不受影响。
// 最近一次的值缓存在 localStorage：冷启动先按它选外框、预载分包，appearance 回来后以接口为准。
// ---------------------------------------------------------------------------
export const SKINS = ['classic', 'capsule', 'vitayr', 'aurora'] as const
export type Skin = (typeof SKINS)[number]

export const SKIN_STORAGE_KEY = 'pandora-portal-skin'

const isSkin = (v: unknown): v is Skin => typeof v === 'string' && (SKINS as readonly string[]).includes(v)

export const skinOf = (appearance: Appearance | undefined): Skin => {
  const skin = appearance?.theme?.skin
  return isSkin(skin) ? skin : 'classic'
}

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

/** 缓存里的界面；没有或被改过按 null（调用方决定等接口还是用缺省）。 */
export function readCachedSkin(storage: StorageLike | null = defaultStorage()): Skin | null {
  try {
    const value = storage?.getItem(SKIN_STORAGE_KEY)
    return isSkin(value) ? value : null
  } catch {
    return null
  }
}

export function writeCachedSkin(skin: Skin, storage: StorageLike | null = defaultStorage()): void {
  try {
    storage?.setItem(SKIN_STORAGE_KEY, skin)
  } catch {
    // 存不进去：下次冷启动多等一次接口
  }
}

/** 把界面写到 <html data-skin>：classic 不写属性（清掉）。 */
export function applySkinAttribute(skin: Skin, root: HTMLElement = document.documentElement): void {
  if (skin === 'classic') root.removeAttribute('data-skin')
  else root.setAttribute('data-skin', skin)
}

export interface SkinState {
  /** 已确定的界面；还没拿到接口、缓存里也没有时为 null */
  skin: Skin | null
}

/**
 * 当前界面：接口回来后以接口为准，接口失败退回 classic；回来之前用缓存，缓存也没有返回 null。
 * 副作用：同步 <html data-skin> 与缓存；aurora 是深色界面，用户没存过明暗偏好时按深色（不写存储）。
 */
export function useSkin(): SkinState {
  const { data, isError } = useAppearance()
  const skin: Skin | null = data ? skinOf(data) : isError ? 'classic' : readCachedSkin()

  useEffect(() => {
    if (!skin) return
    applySkinAttribute(skin)
    // 没自己选过明暗的：aurora 是深色界面按深色，别的界面按默认浅色（缓存还是 aurora 时 theme-boot.js 已先画成深色，这里纠正）；只改页面不写存储
    if (!hasStoredTheme()) presetTheme(skin === 'aurora' ? 'dark' : 'light')
    if (data) writeCachedSkin(skin)
  }, [skin, data])

  return { skin }
}
