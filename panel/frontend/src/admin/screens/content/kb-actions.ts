import type { Article } from './logic'

// 知识库列表的行菜单与批量归档。归档对「版本号最大的已发布版本」调用，没有已发布版本的文章没有可归档的。
// 归档后用户端不再展示；恢复要在文章里再发布一个版本。

export type KbRowKey = 'open' | 'archive'

export interface KbRowEntry {
  key: KbRowKey
  label: string
  danger?: boolean
  separator?: boolean
  reason: string | null
}

export function kbRowEntries(a: Pick<Article, 'published' | 'archived'>): KbRowEntry[] {
  return [
    { key: 'open', label: '查看与编辑', reason: null },
    { key: 'archive', label: '归档', danger: true, separator: true, reason: a.published ? null : a.archived ? '已归档' : '还没有发布的版本，不用归档' },
  ]
}

/** 批量归档：只归档有已发布版本的文章 */
export function kbArchivePlan<T extends Pick<Article, 'published'>>(rows: readonly T[]): { todo: T[]; skipped: T[] } {
  return { todo: rows.filter((a) => a.published !== null), skipped: rows.filter((a) => a.published === null) }
}
