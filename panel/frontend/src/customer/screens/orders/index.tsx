import { useState } from 'react'
import { Segmented } from '@/components/ui/segmented'
import { cn } from '@/lib/utils'
import { formatMoney } from '../../../core/format'
import { href, navigate, useHashLocation } from '../../../core/router'
import { Empty, QueryView, Reveal, Skeleton, Tag } from '../../../ui'
import { Btn, Icon, type IconName } from '../../kit'
import {
  groupByMonth,
  orderTitle,
  shortDateTime,
  statusBadge,
  useOpenOrders,
  useOrder,
  useOrderPages,
  type OrderFilter,
  type OrderRow,
} from '../common/orders'
import { PaymentModal, type PayState } from '../common/PayFlow'
import type { CustomerScreenProps } from '../index'
import { LegacyOrders } from './Legacy'
import { useLegacyOrders } from './legacy-data'
import { CHEVRON, LIST, ListSkeleton, Month, MoreButton, ORDER_ROW, RowContent, useSteadyRow } from './Parts'
import { PendingOrders } from './Pending'
import { Receipt } from './Receipt'

const FILTERS: ReadonlyArray<{ value: OrderFilter; label: string; empty: string }> = [
  { value: 'all', label: '全部', empty: '没有已结束的订单' },
  { value: 'paid', label: '已支付', empty: '没有已支付的订单' },
  { value: 'cancelled', label: '已取消', empty: '没有已取消的订单' },
]

/** 筛选写在地址 `?status=` 里，展开、收起一笔时保留 */
const orderPath = (id?: string) => (id ? `/orders/${encodeURIComponent(id)}` : '/orders')
const goto = (id: string | undefined, filter: OrderFilter) => navigate(orderPath(id), { replace: true, query: { status: filter === 'all' ? undefined : filter } })

export default function Orders({ rest }: CustomerScreenProps) {
  const { query } = useHashLocation()
  const selected = rest[0]
  const returning = selected !== undefined && query.get('paid') === '1'
  const filter = FILTERS.find((f) => f.value === query.get('status'))?.value ?? 'all'
  const [pay, setPay] = useState<PayState | null>(null)
  const pages = useOrderPages(filter)
  // 待支付、列表两样都到了才画：到得有先后（1280 宽 slow 场景差 3 秒多），先到的那块会把下面已画好的顶下去。
  // 迁移前的订单排在最下面，同样等着，不然它先画在骨架下面，列表一到又被推走
  const open = useOpenOrders()
  const waiting = open.isPending || pages.isPending
  // 外框（侧栏计数、「我的」页、角落提醒）一直挂着同一个待支付查询，站内点进来时它多半已在缓存：
  // 进页那一刻就有的，待支付卡直接画真的、只让下面的列表画骨架，列表到了也顶不动上面
  const [warm] = useState(() => !open.isPending)

  const state: PayState | null = returning ? { phase: 'confirm', orderId: selected } : pay
  const closePay = () => {
    setPay(null)
    if (returning) goto(selected, filter)
  }

  return (
    <div data-slot="orders" className="space-y-8 text-foreground">
      <PendingOrders onPay={setPay} hold={waiting && !warm} />
      <OrderList pages={pages} waiting={waiting} filter={filter} selected={selected} />
      {!waiting && <LegacyOrders />}
      <PaymentModal state={state} onClose={closePay} />
    </div>
  )
}

const KIND_ICON: Record<OrderRow['kind'], IconName> = {
  new: 'plans',
  renewal: 'renew',
  topup: 'in',
  upgrade: 'swap',
  stack: 'plus',
  traffic_reset: 'reset',
  // 加油包用加号；独立节点用选购的图标
  boost: 'plus',
  node: 'plans',
}

function OrderList({
  pages,
  waiting,
  filter,
  selected,
}: {
  pages: ReturnType<typeof useOrderPages>
  waiting: boolean
  filter: OrderFilter
  selected: string | undefined
}) {
  // 现在画着的是哪个筛选的结果：新的没回来时还是上一个
  const [shown, setShown] = useState(filter)
  if (shown !== filter && !pages.isPlaceholderData) setShown(filter)
  const hold = useSteadyRow(selected)
  // 只有迁移前的订单时，空状态说的是「本站还没有新订单」（同一查询键，下面那块共用缓存）
  const hasLegacy = (useLegacyOrders().data?.pages[0]?.total ?? 0) > 0
  const rows = pages.data?.pages.flatMap((p) => p.orders) ?? []
  const total = pages.data?.pages[0]?.total ?? 0
  const nothing = shown === 'all' && pages.isSuccess && total === 0
  const standalone = selected !== undefined && pages.isSuccess && !rows.some((r) => r.id === selected)

  if (nothing && !standalone) {
    if ((pages.data.pages[0]?.counts.open ?? 0) > 0) return null
    return <Empty bare title={hasLegacy ? '迁移后还没有新订单' : '还没有订单'} action={<Btn href={href('/plans')}>去选购套餐</Btn>} />
  }

  // 两样都没回来时筛选条也画成骨架，回来后整块换成真的：待支付有几张、有多高事先不知道，
  // 不先画真筛选条：待支付一到就把它连同列表往下顶（12-30 实测 375 宽顶下 274px，layout-shift 0.249）；
  // 也不先给待支付留一块占位：大多数没有待支付的人会看到它凭空出现又收回。
  // 待支付进页时已在缓存的（上面的 warm），卡片已经画在这块骨架上面，这里只剩列表在等
  if (waiting) {
    return (
      <ListSkeleton
        rows={4}
        label="订单加载中"
        iconClass="max-sm:hidden"
        tag={<Tag tone="neutral">已支付</Tag>}
        head={<Segmented label="订单状态" options={FILTERS} value={filter} onChange={() => undefined} className="flex sm:inline-flex" />}
      />
    )
  }

  return (
    <section aria-label="订单记录" className="space-y-6">
      <Segmented label="订单状态" options={FILTERS} value={filter} onChange={(f) => goto(selected, f)} className="flex sm:inline-flex" />
      {standalone && <StandaloneDetail id={selected} filter={filter} />}
      <QueryView
        query={pages}
        isEmpty={() => rows.length === 0}
        empty={<p className="m-0 py-6 text-center text-label text-muted-foreground">{FILTERS.find((f) => f.value === shown)!.empty}</p>}
      >
        {() => (
          <div key={shown} className="stagger-enter space-y-6">
            {groupByMonth(rows).map((g) => (
              <Month key={g.key} label={g.label} {...(g.paid > 0 ? { aside: `已支付 ${formatMoney(g.paid)}` } : {})}>
                {g.rows.map((o) => (
                  <OrderLine
                    key={o.id}
                    order={o}
                    open={o.id === selected}
                    filter={filter}
                    onTap={hold}
                  />
                ))}
              </Month>
            ))}
            {pages.hasNextPage && (
              <MoreButton busy={pages.isFetchingNextPage} onClick={() => void pages.fetchNextPage()}>
                显示更早的订单（还有 {total - rows.length} 笔）
              </MoreButton>
            )}
          </div>
        )}
      </QueryView>
    </section>
  )
}

function OrderLine({ order, open, filter, onTap }: { order: OrderRow; open: boolean; filter: OrderFilter; onTap?: (row: HTMLElement) => void }) {
  const badge = statusBadge(order.status)
  return (
    <div>
      <button
        type="button"
        className={ORDER_ROW}
        aria-expanded={open}
        onClick={(e) => {
          onTap?.(e.currentTarget)
          goto(open ? undefined : order.id, filter)
        }}
      >
        <RowContent
          icon={KIND_ICON[order.kind]}
          iconClass="max-sm:hidden"
          title={orderTitle(order)}
          sub={shortDateTime(order.created_at)}
          amount={formatMoney(order.total_amount)}
          tag={<Tag tone={badge.tone}>{badge.label}</Tag>}
          muted={badge.tone === 'neutral'}
        />
        <Icon name="chev" size={18} className={cn(CHEVRON, open && 'rotate-90')} />
      </button>
      <Reveal open={open}>
        <Receipt id={order.id} />
      </Reveal>
    </div>
  )
}

function StandaloneDetail({ id, filter }: { id: string; filter: OrderFilter }) {
  const detail = useOrder(id)
  if (detail.isError) {
    return <Empty bare title="无权限或不存在" description="这个订单不存在，或不属于当前账号。" />
  }
  return detail.data ? (
    <div className={LIST}>
      <OrderLine order={detail.data} open filter={filter} />
    </div>
  ) : (
    <Skeleton height={64} />
  )
}
