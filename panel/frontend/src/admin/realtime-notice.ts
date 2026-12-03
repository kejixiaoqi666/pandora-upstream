import type { RealtimeStatus } from '../shell/realtime'

// ---------------------------------------------------------------------------
// 后台实时断开提示（批 8.2）：事件流断了，页面就不会随数据变化自己刷新，看上去像「没变化」。
// 停下（4xx，不会再连）立刻提示；连接中 / 重连中持续满 STALL_MS 才提示，免得几秒的抖动也闪一条。
// 纯函数，组件只负责计时与摆放（RealtimeNotice.tsx）。
// ---------------------------------------------------------------------------

export const STALL_MS = 15_000

export type RealtimeNoticeKind = 'stopped' | 'stalled'

/** 连不上的状态：首次连接没成功、断线重连中 */
export function isDown(status: RealtimeStatus): boolean {
  return status === 'connecting' || status === 'reconnecting'
}

/** downLong：这一次连不上已持续满 STALL_MS（由组件计时） */
export function realtimeNotice(status: RealtimeStatus, downLong: boolean): RealtimeNoticeKind | null {
  if (status === 'unavailable') return 'stopped'
  if (isDown(status) && downLong) return 'stalled'
  return null
}

export const NOTICE_TEXT: Record<RealtimeNoticeKind, string> = {
  stalled: '实时更新连接中断，正在重连；页面数据可能不是最新。',
  stopped: '实时更新已停止，页面数据不会自动刷新。',
}
