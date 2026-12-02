import { reasonLabel } from '../guard/logic'
import type { ScopeStats } from '../guard/schemas'

/** 安全中心首页「防御概况」的口径（2026-11-13，用户「做第 3 步」）：两个范围（订阅、网站）合在一起看 */

type Scopes = { subscription: ScopeStats; site: ScopeStats }

export interface HomeTotals {
  /** 真拦下：已拦 + 给了假订阅 */
  blocked: number
  /** 要求先验证 */
  challenged: number
  /** 只记录模式下本该处置的（本应拦 + 本应给假订阅） */
  would: number
}

export function homeTotals(scope: Scopes): HomeTotals {
  const out: HomeTotals = { blocked: 0, challenged: 0, would: 0 }
  for (const s of [scope.subscription, scope.site]) {
    out.blocked += s.totals.blocked + s.totals.honeypot
    out.challenged += s.totals.challenged
    out.would += s.totals.would_block + s.totals.would_honeypot
  }
  return out
}

export interface HomeReason {
  reason: string
  label: string
  n: number
  /** 占最多那条的百分比，画条形用，有数时至少 4 */
  pct: number
}

/** 命中原因两个范围相加，按次数从多到少取前 limit 条 */
export function homeReasons(scope: Scopes, limit = 5): HomeReason[] {
  const sum = new Map<string, number>()
  for (const s of [scope.subscription, scope.site]) {
    for (const [reason, n] of Object.entries(s.reasons)) sum.set(reason, (sum.get(reason) ?? 0) + n)
  }
  const rows = [...sum.entries()].filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  const top = rows[0]?.[1] ?? 0
  return rows.slice(0, limit).map(([reason, n]) => ({ reason, label: reasonLabel(reason), n, pct: barPct(n, top) }))
}

/** 排行的条形宽度：占第一名的百分比，有数时至少 4 */
export function barPct(n: number, top: number): number {
  return top <= 0 || n <= 0 ? 0 : Math.max(4, Math.round((n / top) * 100))
}
