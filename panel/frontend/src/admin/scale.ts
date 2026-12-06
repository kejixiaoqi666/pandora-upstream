import { useSyncExternalStore } from 'react'

// ---------------------------------------------------------------------------
// 后台界面大小：大屏上整体放大，不让页面缩在一小块里。
// 用 CSS zoom 整体缩放（字、间距、侧栏一起变），并把缩放系数写到 --ui-zoom：
// zoom 会把 100vh 一并放大，所以全部 vh 写成 calc(100vh / var(--ui-zoom, 1)) 补回来。
// 缩放只在后台外框挂上期间生效（Shell 挂载时调 useApplyUiScale），登录页与用户端不受影响。
// 偏好存 localStorage，取值只有下面两个固定字符串，不含任何秘密。
//
// 只有两档（xiaobai 12-06 定，原来 自动/标准/大/特大/超大/最大 六档）：
// - 标准：按屏幕自动定倍数（普通屏 1×，2K、4K 且系统没放大时自动放大，见 autoScale）；
// - 大：在标准的基础上再放大 LARGE_FACTOR，给嫌字小的人（当初加这个设置的原因）。
// ---------------------------------------------------------------------------
export type ScalePref = 'standard' | 'large'

export const SCALE_STORAGE_KEY = 'pandora-admin-scale'

export const SCALE_CHOICES: ReadonlyArray<{ value: ScalePref; label: string }> = [
  { value: 'standard', label: '标准' },
  { value: 'large', label: '大' },
]

/** 「大」比「标准」多放大的倍数：13px 正文 → 约 16px */
export const LARGE_FACTOR = 1.25

/** 六档时代存下的旧值：放大过（1.25 及以上）的人归「大」，自动与 1× 归「标准」 */
const LEGACY_LARGE = new Set(['1.25', '1.5', '1.75', '2'])

/** 任何不认识的值（缺失、被篡改）都按标准；六档时代的旧值按上面归档。 */
export function parseScalePref(value: string | null | undefined): ScalePref {
  if (value === 'large' || (value != null && LEGACY_LARGE.has(value))) return 'large'
  return 'standard'
}

/**
 * 自动档（主内容）：按屏幕的物理像素（CSS 宽度 × 系统缩放比例）定「总放大倍数」，再扣掉系统已经放大的部分。
 * 2K（2560×1440）总放大 1.2，4K（3840×2160）1.5；1K 及以下、笔记本屏保持 1（用户 11-03 要主内容停在 1 倍，
 * 详细数据放大了就太大）。4K 屏系统缩放 100% → 页面放大 1.5；125% → 1.2；150%（最常见）及以上 → 不再放大。
 * 侧栏另算：大屏（物理宽 ≥ 1800）上再多放大 SIDEBAR_BOOST，侧栏的字才不会比主内容小一截；
 * 窗口不够高（主内容放大后的 CSS 高度 < SIDEBAR_BOOST_MIN_HEIGHT）时不放大，免得导航放不下、「设置」「安全」被挤出视野。
 */
export const TOTAL_SCALE_TIERS: ReadonlyArray<readonly [minPhysicalWidth: number, total: number]> = [
  [3600, 1.5],
  [2400, 1.2],
]

export const SIDEBAR_BOOST = 1.15
const SIDEBAR_BOOST_MIN_WIDTH = 1800
/** 侧栏整列（站点名、搜索、14 个导航项、账户区）约 820 高，放大 1.15 后要约 950 才放得下 */
const SIDEBAR_BOOST_MIN_HEIGHT = 960

export function autoScale(width: number, dpr: number): number {
  const ratio = dpr > 0 ? dpr : 1
  const physical = width * ratio
  const total = TOTAL_SCALE_TIERS.find(([min]) => physical >= min)?.[1] ?? 1
  const zoom = total / ratio
  // 差不到 4% 就不动；其余取 0.05 的整数倍，免得出现 1.0833 这种放大后字体发虚的倍数
  return zoom < 1.04 ? 1 : Math.round(zoom * 20) / 20
}

/** 侧栏比主内容多放大的倍数：物理宽度 ≥ 1800 且窗口够高（height 是主内容放大后的 CSS 高度）时是 SIDEBAR_BOOST，其余 1。 */
export function sidebarBoost(width: number, height: number, dpr: number): number {
  const ratio = dpr > 0 ? dpr : 1
  return width * ratio >= SIDEBAR_BOOST_MIN_WIDTH && height >= SIDEBAR_BOOST_MIN_HEIGHT ? SIDEBAR_BOOST : 1
}

export function resolveScale(pref: ScalePref, width: number, dpr: number): number {
  const base = autoScale(width, dpr)
  // 取 0.05 的整数倍，同 autoScale 的理由
  return pref === 'large' ? Math.round(base * LARGE_FACTOR * 20) / 20 : base
}

const listeners = new Set<() => void>()
let current: ScalePref | null = null

function read(): ScalePref {
  if (current !== null) return current
  try {
    current = parseScalePref(window.localStorage.getItem(SCALE_STORAGE_KEY))
  } catch {
    current = 'standard'
  }
  return current
}

export function setScalePref(pref: ScalePref): void {
  current = pref
  try {
    window.localStorage.setItem(SCALE_STORAGE_KEY, pref)
  } catch {
    // 存不进去也照样生效，只是刷新后回到标准
  }
  listeners.forEach((notify) => notify())
}

function subscribe(notify: () => void): () => void {
  listeners.add(notify)
  return () => listeners.delete(notify)
}

export function useScalePref(): ScalePref {
  return useSyncExternalStore(subscribe, read, () => 'standard')
}

/**
 * 把缩放写到 <html>：主内容的 zoom 与供 CSS 补偿 vh 的 --ui-zoom，以及侧栏多放大的 --side-zoom
 * （侧栏在自己身上再 zoom 一次，所以侧栏实际放大 = scale × boost）；等于 1 的都清掉。
 */
export function applyScale(scale: number, boost = 1, root: HTMLElement = document.documentElement): void {
  const set = (name: string, value: number) => (value === 1 ? root.style.removeProperty(name) : root.style.setProperty(name, String(value)))
  set('zoom', scale)
  set('--ui-zoom', scale)
  set('--side-zoom', boost)
}
