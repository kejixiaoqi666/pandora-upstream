// 用户详情「历史订单」页签（只读）：这个人从旧站迁入的订单，读 GET v1/legacy-orders?user_id=。
// 只是留档：不进账本、不能操作，和「订单与余额」里本站的订单是两回事；没有这类订单的人不显示这个页签（detail.ts 的 visibleDetailTabs）。
import { useState } from 'react'
import { formatDateTime, formatMoney } from '../../../core/format'
import { Empty, Pager, QueryView, Table, Tag } from '../../../ui'
import { SectionTitle } from '../../kit'
import { LEGACY_KINDS, LEGACY_STATUSES, legacyAmountNotes, legacyPlanLine, type LegacyRow } from '../billing/legacy'
import { LEGACY_ORDERS_PAGE, useUserLegacyOrders, type UserDetail } from './api'
import css from './Legacy.module.css'

const status = (o: LegacyRow) => <Tag tone={LEGACY_STATUSES[o.status].tone}>{LEGACY_STATUSES[o.status].label}</Tag>

export function LegacyOrdersTab({ d }: { d: UserDetail }) {
  const [offset, setOffset] = useState(0)
  const q = useUserLegacyOrders(d.id, offset)

  return (
    <section>
      <SectionTitle hint="从旧站迁入 · 只读留档">历史订单</SectionTitle>
      <QueryView
        query={q}
        isEmpty={(p) => p.total === 0}
        rows={4}
        empty={<Empty bare title="没有迁入的历史订单" description="这个账号在旧站没有订单，或不是从旧站迁入的。" />}
      >
        {(page) => (
          <Table
            boxed
            fixedLayout
            label="历史订单"
            rowKey={(o) => o.id}
            rows={page.orders}
            columns={[
              {
                key: 'no',
                header: '订单号',
                width: '188px',
                mono: true,
                render: (o) => (
                  <>
                    <div className={css.line} title={o.trade_no}>{o.trade_no}</div>
                    <div className={`m-only ${css.sub}`}>{`${LEGACY_KINDS[o.kind]} · ${legacyPlanLine(o)}`}</div>
                    <div className={`m-only ${css.sub}`}>{formatDateTime(o.created_at)}</div>
                  </>
                ),
              },
              {
                key: 'what',
                header: '内容',
                hideOnMobile: true,
                render: (o) => (
                  <div className={css.what}>
                    <Tag tone="neutral">{LEGACY_KINDS[o.kind]}</Tag>
                    <span className={css.line} title={legacyPlanLine(o)}>{legacyPlanLine(o)}</span>
                  </div>
                ),
              },
              {
                key: 'amount',
                header: '金额',
                width: '128px',
                align: 'right',
                mono: true,
                render: (o) => (
                  <>
                    <div className={css.line}>{formatMoney(o.total_amount)}</div>
                    {legacyAmountNotes(o).map((n) => (
                      <div key={n} className={css.sub}>{n}</div>
                    ))}
                    <div className="m-only">{status(o)}</div>
                  </>
                ),
              },
              {
                key: 'status',
                header: '状态 / 方式',
                width: '104px',
                hideOnMobile: true,
                render: (o) => (
                  <>
                    <div>{status(o)}</div>
                    <div className={css.sub} title={o.payment_name ?? undefined}>{o.payment_name ?? '—'}</div>
                  </>
                ),
              },
              {
                key: 'time',
                header: '下单 / 付款',
                width: '148px',
                hideOnMobile: true,
                render: (o) => (
                  <>
                    <div className={css.sub}>{formatDateTime(o.created_at)}</div>
                    <div className={css.sub}>{o.paid_at ? `付 ${formatDateTime(o.paid_at)}` : '未付款'}</div>
                  </>
                ),
              },
            ]}
            footer={
              page.total > LEGACY_ORDERS_PAGE ? (
                <Pager inline total={page.total} limit={LEGACY_ORDERS_PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span>共 {page.total} 笔 · 只读，不计入本站收入与余额</span>
              )
            }
          />
        )}
      </QueryView>
    </section>
  )
}
