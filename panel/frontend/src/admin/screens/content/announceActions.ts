import type { Announcement } from './schemas'
import { annActions, annFormFrom, type AnnForm } from './logic'

// 公告列表的行菜单与批量撤回（对照 Xboard：列表上直接操作，不必先点进去）。
// 撤回不可恢复（只能复制为新公告），所以列表里的撤回一律先弹确认框。

export type AnnouncementRowKey = 'edit' | 'copy' | 'withdraw'

export interface AnnouncementRowEntry {
  key: AnnouncementRowKey
  label: string
  danger?: boolean
  separator?: boolean
  /** 不能做时写原因（灰着显示） */
  reason: string | null
}

export function announcementRowEntries(a: Pick<Announcement, 'status' | 'publish_at'>): AnnouncementRowEntry[] {
  const can = annActions(a.status, a.publish_at ?? '')
  return [
    { key: 'edit', label: can.readOnly ? '查看' : '编辑', reason: null },
    { key: 'copy', label: '复制为新公告', reason: null },
    { key: 'withdraw', label: '撤回', danger: true, separator: true, reason: can.withdraw ? null : a.status === 'withdrawn' ? '已撤回' : '草稿不用撤回，直接编辑或不发布即可' },
  ]
}

/** 复制为新公告：沿用内容，清掉发布与下线时间 */
export function announcementCopyForm(a: Announcement): AnnForm {
  return { ...annFormFrom(a), publishAt: '', expiresAt: '' }
}

/** 批量撤回：只撤已发布与定时的，草稿与已撤回的跳过 */
export function announcementWithdrawPlan<T extends Pick<Announcement, 'status' | 'publish_at'>>(rows: readonly T[]): { todo: T[]; skipped: T[] } {
  const todo: T[] = []
  const skipped: T[] = []
  for (const a of rows) (annActions(a.status, a.publish_at ?? '').withdraw ? todo : skipped).push(a)
  return { todo, skipped }
}
