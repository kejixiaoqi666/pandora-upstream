const isApple = (platform: string) => /Mac|iPhone|iPad|iPod/i.test(platform)

/** 唤起 ⌘K 的快捷键写法：苹果设备写 ⌘K，其余写 Ctrl K（两个键位 Shell 都认） */
export function paletteShortcut(platform: string): string {
  return isApple(platform) ? '⌘K' : 'Ctrl K'
}

/** 提交快捷键（工单回复框）：苹果设备写 ⌘↵，其余写 Ctrl+Enter（两个键位都认） */
export function submitShortcut(platform: string): string {
  return isApple(platform) ? '⌘↵' : 'Ctrl+Enter'
}

const PLATFORM = typeof navigator === 'undefined' ? '' : navigator.platform

export const PALETTE_SHORTCUT = paletteShortcut(PLATFORM)

export const SUBMIT_SHORTCUT = submitShortcut(PLATFORM)
