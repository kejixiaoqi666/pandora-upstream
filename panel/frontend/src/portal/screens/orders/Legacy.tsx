import { useInfiniteQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { formatMoney } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Tag } from '../../../ui'
import { GroupHeader, IconDisc, Num, Rows } from '../../kit'
import { shortDateTime } from '../common/orders'
import css from './Orders.module.css'

// GET v1/legacy-orders：迁入的旧站订单，只读留档（不能支付、不能取消）；没有迁入过的账号 total 为 0，整块不显示
const legacyOrderSchema = z.object({
  id: z.string(),
  trade_no: z.string(),
  kind: z.enum(['new', 'renewal', 'upgrade', 'reset_traffic']),
  status: z.enum(['completed', 'cancelled', 'offset']),
  plan_name: z.string().nullable(),
  period: z.string(),
  total_amount: z.number().int(),
  payment_name: z.string().nullable(),
  created_at: z.string(),
  paid_at: z.string().nullable(),
})
const legacyPageSchema = z.object({ orders: z.array(legacyOrderSchema), total: z.number().int() })
export type LegacyOrder = z.output<typeof legacyOrderSchema>

const PAGE = 10

const PERIOD_LABELS: Readonly<Record<string, string>> = {
  monthly: '月付',
  quarterly: '季付',
  half_yearly: '半年付',
  yearly: '年付',
  two_yearly: '两年付',
  three_yearly: '三年付',
  onetime: '一次性',
}

const KIND_LABELS: Readonly<Record<LegacyOrder['kind'], string>> = {
  new: '新购',
  renewal: '续费',
  upgrade: '变更套餐',
  reset_traffic: '流量重置',
}

const STATUS_BADGES: Readonly<Record<LegacyOrder['status'], { label: string; tone: 'ok' | 'neutral' }>> = {
  completed: { label: '已支付', tone: 'ok' },
  offset: { label: '已折抵', tone: 'neutral' },
  cancelled: { label: '已取消', tone: 'neutral' },
}

export function legacyTitle(o: Pick<LegacyOrder, 'kind' | 'plan_name' | 'period'>): string {
  if (o.kind === 'reset_traffic') return `流量重置${o.plan_name ? ` · ${o.plan_name}` : ''}`
  const name = o.plan_name ?? '套餐'
  const period = PERIOD_LABELS[o.period]
  const kind = o.kind === 'new' ? '' : KIND_LABELS[o.kind]
  return [name, period, kind].filter(Boolean).join(' · ')
}

/** 订单页底部的「迁移前的订单」：迁自旧站的历史订单，只读。 */
export function LegacyOrders() {
  const api = useApi()
  const pages = useInfiniteQuery({
    queryKey: ['portal', 'orders', 'legacy'],
    queryFn: ({ pageParam, signal }) => api.get('v1/legacy-orders', legacyPageSchema, { query: { limit: PAGE, offset: pageParam }, signal }),
    initialPageParam: 0,
    getNextPageParam: (last, all) => {
      const loaded = all.reduce((n, p) => n + p.orders.length, 0)
      return loaded < last.total ? loaded : undefined
    },
  })
  const rows = pages.data?.pages.flatMap((p) => p.orders) ?? []
  const total = pages.data?.pages[0]?.total ?? 0
  if (total === 0) return null
  return (
    <div>
      <GroupHeader aside={<span className={css.sum}>共 {total} 笔，只读</span>}>迁移前的订单</GroupHeader>
      <Rows>
        {rows.map((o) => {
          const badge = STATUS_BADGES[o.status]
          return (
            <div key={o.id} className={`${css.od} ${badge.tone === 'neutral' ? css.off : ''}`}>
              <div className={css.odRow}>
                <IconDisc name="orders" tone={badge.tone === 'neutral' ? 'muted' : 'brand'} className={css.odIco} />
                <span className={css.rt}>
                  <b>{legacyTitle(o)}</b>
                  <small>
                    <Num className={css.mono}>{o.trade_no}</Num> · {shortDateTime(o.paid_at ?? o.created_at)}
                    {o.payment_name ? ` · ${o.payment_name}` : ''}
                  </small>
                </span>
                <span className={css.oa}>
                  <Num>{formatMoney(o.total_amount)}</Num>
                  <Tag tone={badge.tone}>{badge.label}</Tag>
                </span>
              </div>
            </div>
          )
        })}
      </Rows>
      {pages.hasNextPage && (
        <button type="button" className={css.more} disabled={pages.isFetchingNextPage} onClick={() => void pages.fetchNextPage()}>
          {pages.isFetchingNextPage ? '正在加载…' : `显示更早的订单（还有 ${total - rows.length} 笔）`}
        </button>
      )}
    </div>
  )
}
