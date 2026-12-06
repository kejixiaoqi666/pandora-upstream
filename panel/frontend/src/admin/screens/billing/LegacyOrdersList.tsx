import { useState } from 'react'
import { useQuery, keepPreviousData } from '@tanstack/react-query'
import { formatDateTime, formatMoney } from '../../../core/format'
import { navigate, type RouteQuery } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Empty, Pager, QueryView, SearchField, Table, Tag, Toolbar, Button, type TableColumn } from '../../../ui'
import { AccountLink } from '../../kit'
import { legacyPeriodLabel } from '../../../core/legacy-orders'
import { LEGACY_KINDS as KINDS, LEGACY_STATUSES as STATUSES, legacyPageSchema, type LegacyRow } from './legacy'
import css from './Orders.module.css'

const PAGE = 25

function useLegacyOrders(q: string, offset: number) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'billing', 'legacy-orders', q, offset],
    queryFn: ({ signal }) => api.get('v1/legacy-orders', legacyPageSchema, { signal, query: { q: q || undefined, limit: PAGE, offset } }),
    placeholderData: keepPreviousData,
  })
}

const columns: TableColumn<LegacyRow>[] = [
  { key: 'no', header: '订单号', width: '220px', mono: true, render: (o) => o.trade_no },
  { key: 'user', header: '用户', hideOnMobile: true, render: (o) => <span className={css.ellipsis}><AccountLink email={o.user_email} /></span> },
  { key: 'kind', header: '类型', width: '88px', hideOnMobile: true, render: (o) => <Tag tone="neutral">{KINDS[o.kind]}</Tag> },
  { key: 'plan', header: '套餐', hideOnMobile: true, render: (o) => <span className={css.ellipsis}>{o.plan_name ?? '—'}</span> },
  { key: 'cycle', header: '周期', width: '90px', hideOnMobile: true, render: (o) => <span className={css.muted}>{legacyPeriodLabel(o.period)}</span> },
  { key: 'amount', header: '金额', width: '110px', align: 'right', render: (o) => <span className="num">{formatMoney(o.total_amount)}</span> },
  { key: 'commission', header: '佣金', width: '90px', align: 'right', hideOnMobile: true, render: (o) => <span className="num">{o.commission_amount > 0 ? formatMoney(o.commission_amount) : '—'}</span> },
  { key: 'pay', header: '支付方式', width: '110px', hideOnMobile: true, render: (o) => <span className={css.muted}>{o.payment_name ?? '—'}</span> },
  { key: 'status', header: '状态', width: '80px', hideOnMobile: true, render: (o) => <Tag tone={STATUSES[o.status].tone}>{STATUSES[o.status].label}</Tag> },
  { key: 'created', header: '创建时间', width: '150px', align: 'right', hideOnMobile: true, render: (o) => <span className={css.small}>{formatDateTime(o.created_at)}</span> },
]

/** 「迁移前订单」：从旧系统迁入的历史订单，只读，不能操作。 */
export function LegacyOrdersList({ back }: { back: RouteQuery }) {
  const [q, setQ] = useState('')
  const [offset, setOffset] = useState(0)
  const orders = useLegacyOrders(q.trim(), offset)
  const total = orders.data?.total ?? 0
  return (
    <div className={css.page}>
      <Toolbar>
        <Button onClick={() => navigate('/billing/orders', { query: back })}>← 回到本站订单</Button>
        <SearchField
          aria-label="搜索迁移前订单"
          placeholder="订单号或用户邮箱"
          value={q}
          onChange={(e) => {
            setQ(e.target.value)
            setOffset(0)
          }}
        />
      </Toolbar>
      <QueryView
        query={orders}
        rows={8}
        isEmpty={(d) => d.orders.length === 0}
        empty={<Empty bare title={q ? '没有符合条件的订单' : '没有迁移前的订单'} description="这里是从旧系统迁入的历史订单，只读。" />}
      >
        {(d) => (
          <Table
            label="迁移前订单列表"
            columns={columns}
            rows={d.orders}
            rowKey={(o) => o.id}
            boxed
            footer={
              <>
                <span className={css.footerText}>{`共 ${total.toLocaleString('en-US')} 条 · 只读`}</span>
                <Pager inline total={total} limit={PAGE} offset={offset} onChange={setOffset} />
              </>
            }
          />
        )}
      </QueryView>
    </div>
  )
}
