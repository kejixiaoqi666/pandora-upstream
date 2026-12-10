import { useInfiniteQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { formatMoney } from '../../../core/format'
import { legacyOrderSchema, legacyPeriodLabel } from '../../../core/legacy-orders'
import { useApi } from '../../../shell/runtime'
import type { IconName } from '../../kit'

// ---------------------------------------------------------------------------
// 迁移前的订单（GET v1/legacy-orders，Go order handler/legacy.go 的 myLegacyOrdersResponse）：
// 从旧站迁过来的本人订单，只读留档；新的在前，limit / offset 分页（缺省 20、上限 100）。
// ---------------------------------------------------------------------------
export const legacyPageSchema = z.object({ orders: z.array(legacyOrderSchema), total: z.number().int() })
export type LegacyOrder = z.output<typeof legacyOrderSchema>

const PAGE = 20

export function useLegacyOrders() {
  const api = useApi()
  return useInfiniteQuery({
    queryKey: ['customer', 'orders', 'legacy'],
    queryFn: ({ pageParam, signal }) => api.get('v1/legacy-orders', legacyPageSchema, { signal, query: { limit: PAGE, offset: pageParam } }),
    initialPageParam: 0,
    getNextPageParam: (last, pages) => {
      const loaded = pages.reduce((n, p) => n + p.orders.length, 0)
      return last.orders.length > 0 && loaded < last.total ? loaded : undefined
    },
    // 只读留档，不会变
    staleTime: Infinity,
  })
}

export const LEGACY_ICON: Readonly<Record<LegacyOrder['kind'], IconName>> = { new: 'plans', renewal: 'renew', upgrade: 'swap', reset_traffic: 'reset' }

/** 状态标签：offset 是旧站换套餐时这笔已算进新套餐的价钱里 */
export const LEGACY_BADGE: Readonly<Record<LegacyOrder['status'], { label: string; tone: 'ok' | 'neutral' }>> = {
  completed: { label: '已支付', tone: 'ok' },
  offset: { label: '已换套餐', tone: 'neutral' },
  cancelled: { label: '已取消', tone: 'neutral' },
}

/** 标题同新订单的口径（common/orders.ts 的 orderTitle）：「年卡 · 年付」「年卡 · 年付续费」「年卡 · 变更套餐」「年卡 · 流量重置」 */
export function legacyTitle(o: Pick<LegacyOrder, 'kind' | 'plan_name' | 'period'>): string {
  const plan = o.plan_name ?? '旧站套餐'
  const period = legacyPeriodLabel(o.period)
  const named = period !== '—' && period !== '' ? period : ''
  switch (o.kind) {
    case 'renewal':
      return `${plan} · ${named ? `${named}续费` : '续费'}`
    case 'upgrade':
      return `${plan} · 变更套餐`
    case 'reset_traffic':
      return `${plan} · 流量重置`
    default:
      return named ? `${plan} · ${named}` : plan
  }
}

/** 展开后的金额行：只列有的项；总额一行在最后（旧站记的 total 已是减去优惠、加上手续费后的应付） */
export function legacyLines(o: LegacyOrder): Array<{ k: string; v: string; minus?: boolean; total?: boolean }> {
  const lines: Array<{ k: string; v: string; minus?: boolean; total?: boolean }> = []
  if (o.discount_amount > 0) lines.push({ k: '优惠', v: formatMoney(o.discount_amount), minus: true })
  if (o.handling_amount > 0) lines.push({ k: '手续费', v: formatMoney(o.handling_amount) })
  if (o.balance_amount > 0) lines.push({ k: '余额支付', v: formatMoney(o.balance_amount) })
  lines.push({ k: o.status === 'cancelled' ? '订单金额' : '合计', v: formatMoney(o.total_amount), total: true })
  return lines
}
