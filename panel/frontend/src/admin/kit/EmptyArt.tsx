import { HugeiconsIcon } from '@hugeicons/react'
import type { ModuleKey } from '../modules'
import { NAV_ICONS } from '../nav-icons'

/**
 * 空状态插图（2026-11-10 第四批）：交给 ui `Empty` 的 `icon` 槽，画的是该模块在侧栏里的同一枚图标，
 * 让「还没有 X」的首屏空状态与导航对得上；筛选不中、读取失败这类次级空状态不用它。
 */
export function EmptyArt({ module }: { module: ModuleKey }) {
  return <HugeiconsIcon icon={NAV_ICONS[module]} size={20} strokeWidth={1.6} />
}
