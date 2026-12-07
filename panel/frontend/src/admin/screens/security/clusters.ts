// 风控：共享 IP 聚类的风险等级、归属地、复核状态、批量停用的校验与结果（12-07 从 logic.ts 拆出，只搬不改）

import { formatDateTime } from '../../../core/format'
import type { TagTone } from '../../../ui'
import type { Cluster, ClusterDisabled, ClusterReview, Risk, SkipReason } from './schemas'
import { NETWORK_KIND_LABEL } from '../../network-kind'

// ---------------------------------------------------------------------------
// 风控：共享 IP 聚类
// ---------------------------------------------------------------------------
export const RISK_LABEL: Record<Risk, string> = { high: '高风险', mid: '中风险', low: '低风险' }

export const RISK_TONE: Record<Risk, TagTone> = { high: 'danger', mid: 'warn', low: 'neutral' }

export function clusterPlace(c: Pick<Cluster, 'geo' | 'network_kind'>): string {
  const kind = NETWORK_KIND_LABEL[c.network_kind]
  return [c.geo || '归属地未知', kind].filter(Boolean).join(' · ')
}

type ReviewState = { kind: 'open' } | { kind: 'expired' } | { kind: 'normal'; until: string } | { kind: 'disabled'; at: string }

/** 复核结论：标记正常有 30 天有效期，过期即重新提示；停用没有有效期 */
export function reviewState(review: ClusterReview | null, now: Date = new Date()): ReviewState {
  if (!review) return { kind: 'open' }
  if (review.decision === 'disabled') return { kind: 'disabled', at: review.decided_at }
  if (review.expires_at && new Date(review.expires_at).getTime() <= now.getTime()) return { kind: 'expired' }
  return { kind: 'normal', until: review.expires_at ?? review.decided_at }
}

export function reviewText(state: ReviewState): string | null {
  switch (state.kind) {
    case 'normal':
      return `已标记为正常，${formatDateTime(state.until).slice(5, 10)} 前不再提示`
    case 'disabled':
      return `已于 ${formatDateTime(state.at).slice(5)} 禁用账号`
    case 'expired':
      return '标记正常已满 30 天，重新提示'
    default:
      return null
  }
}

/** 风控的分段筛选：待处理 = 后端默认列表（不含 30 天内标记正常的），已标记正常 / 全部取 include_reviewed=1 的列表 */
export type ClusterView = 'open' | 'done' | 'all'

/** 当前有效的「标记正常」（过期的不算） */
export function isMarkedNormal(c: Pick<Cluster, 'review'>, now: Date = new Date()): boolean {
  return reviewState(c.review, now).kind === 'normal'
}

/** 分段的列表与计数：open 来自默认列表，done / all 来自含已标记正常的列表；任一列表还没到时为 null */
export function clusterViews(open: readonly Cluster[] | undefined, all: readonly Cluster[] | undefined, now: Date = new Date()): Record<ClusterView, readonly Cluster[] | null> {
  return {
    open: open ?? null,
    done: all ? all.filter((c) => isMarkedNormal(c, now)) : null,
    all: all ?? null,
  }
}

const OFF = new Set(['suspended', 'banned'])

/** 能停用的成员：已停用 / 已封禁的后端会跳过（already_disabled），前端先不列；后台账号只有后端知道，照样交给它跳过 */
export function disableCandidates(c: Pick<Cluster, 'users'>) {
  return c.users.filter((u) => !OFF.has(u.status))
}

export const USER_STATUS_LABEL: Record<string, string> = { pending: '待验证', active: '正常', suspended: '已停用', banned: '已封禁', deletion_scheduled: '待注销', anonymized: '已注销', deleted: '已注销' }

const runes = (s: string) => [...s].length

/** 与 normalizeDisableInput 同键同文案：原因 5–500 字，账号 1–200 个 */
export function validateDisable(userIds: readonly string[], reason: string): Record<string, string> {
  const fields: Record<string, string> = {}
  const n = runes(reason.trim())
  if (n < 5 || n > 500) fields.reason = '原因必须为 5 到 500 字'
  if (userIds.length === 0 || userIds.length > 200) fields.user_ids = '请选择 1 到 200 个账号'
  return fields
}

const SKIP_LABEL: Record<SkipReason, string> = { self: '自己', administrator: '后台账号', not_member: '已不在聚类里', already_disabled: '已停用' }

export function disableSummary(r: ClusterDisabled): { message: string; ok: boolean } {
  const counts = new Map<SkipReason, number>()
  for (const s of r.skipped) counts.set(s.reason, (counts.get(s.reason) ?? 0) + 1)
  const why = [...counts].map(([reason, n]) => `${SKIP_LABEL[reason]} ${n}`).join('、')
  if (r.disabled === 0) return { message: `一个账号都没有禁用${why ? `：跳过 ${why}` : ''}`, ok: false }
  return { message: `已禁用 ${r.disabled} 个账号${why ? `，跳过 ${r.skipped.length} 个（${why}）` : ''}`, ok: true }
}

/** 写成功后就地补到缓存里：卡片按设计稿留在原位、显示结果行，下次重拉（默认列表不含已标记正常的）才消失 */
export function withReview(clusters: readonly Cluster[], key: string, review: ClusterReview): Cluster[] {
  return clusters.map((c) => (c.key === key ? { ...c, review } : c))
}

/** 停用成功：被停掉的成员标成 suspended；一个都没停成时后端不写结论，这里也不写 */
export function withDisabled(clusters: readonly Cluster[], key: string, requested: readonly string[], r: ClusterDisabled, now: Date = new Date()): Cluster[] {
  if (r.disabled === 0) return [...clusters]
  const skipped = new Set(r.skipped.map((s) => s.user_id))
  const done = new Set(requested.filter((id) => !skipped.has(id)))
  return clusters.map((c) =>
    c.key === key
      ? {
          ...c,
          users: c.users.map((u) => (done.has(u.id) ? { ...u, status: 'suspended' } : u)),
          review: { decision: 'disabled', decided_at: now.toISOString(), expires_at: null },
        }
      : c,
  )
}
