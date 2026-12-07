import { formatDateTime, formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Button, Empty, StatStrip, Table, Tag } from '../../../ui'
import { SectionTitle } from '../../kit'
import type { UserDetail } from './queries'
import css from './Detail.module.css'
import { planMetaLine } from './detail'
import {
  currentSubscription,
  SUB_STATUS_VIEW,
  subName,
  trafficQuota,
  trafficView,
} from './logic'
import { ORDER_STATUS_VIEW, orderWhat } from '../billing/order-view'

export function ProfileTab({ d, now, onViewOrders }: { d: UserDetail; now: Date; onViewOrders: () => void }) {
  const s = currentSubscription(d.subscriptions)
  const quota = s ? trafficQuota(s.quotas) : undefined
  const traf = quota ? trafficView(quota.limit, quota.consumed) : null
  const recent = d.recent_orders.slice(0, 3)

  return (
    <>
      <StatStrip
        label="用户统计"
        items={[
          { label: '累计实付', value: formatMoney(d.stats.paid_total) },
          { label: '订单数', value: String(d.stats.order_count) },
          { label: '邀请人数', value: String(d.stats.referral_count) },
        ]}
      />

      <section>
        <SectionTitle>当前套餐</SectionTitle>
        <div className={css.plan}>
          {s ? (
            <>
              <div className={css.planTitle}>
                <span>{subName(s)}</span>
                <span className={css.planSpacer} />
                <Tag tone={SUB_STATUS_VIEW[s.status].tone}>{SUB_STATUS_VIEW[s.status].label}</Tag>
              </div>
              <div className={css.planMeta}>{planMetaLine(s, now)}</div>
              {quota && traf && (
                <div className={css.traf}>
                  <span className="num">{traf.text}</span>
                  <div className={css.bar}>
                    <i
                      className={traf.tone === 'warn' ? css.barWarn : traf.tone === 'danger' ? css.barDanger : undefined}
                      style={{ width: `${traf.percent}%` }}
                    />
                  </div>
                </div>
              )}
            </>
          ) : (
            <p className={css.planEmpty}>没有订阅</p>
          )}
        </div>
      </section>

      <section>
        <SectionTitle action={d.recent_orders.length > 0 ? <Button size="xs" variant="text" onClick={onViewOrders}>查看全部</Button> : undefined}>
          最近订单
        </SectionTitle>
        <Table
          boxed
          label="最近订单"
          rowKey={(o) => o.id}
          rows={recent}
          onRowClick={(o) => navigate(`/billing/orders/${encodeURIComponent(o.id)}`)}
          empty={<Empty bare title="还没有订单" description="用户在用户端下单，或在订单页人工开单后，这里会出现。" />}
          columns={[
            {
              key: 'no',
              header: '订单号',
              mono: true,
              render: (o) => (
                <span className={css.oid}>
                  {o.order_no}
                  {o.manual && <Tag tone="outline">人工</Tag>}
                </span>
              ),
            },
            {
              key: 'what',
              hideOnMobile: true,
              header: '内容',
              render: (o) => <span className={css.dim}>{orderWhat(o)}</span>,
            },
            {
              key: 'amt',
              header: '金额',
              align: 'right',
              render: (o) => <span className={`${css.amt} num`}>{formatMoney(o.paid_amount || o.payable_amount)}</span>,
            },
            {
              key: 'at',
              hideOnMobile: true,
              header: '下单时间',
              align: 'right',
              render: (o) => <span className={css.dim}>{formatDateTime(o.created_at)}</span>,
            },
            {
              key: 'st',
              header: '状态',
              align: 'right',
              render: (o) => <Tag tone={ORDER_STATUS_VIEW[o.status].tone}>{ORDER_STATUS_VIEW[o.status].label}</Tag>,
            },
          ]}
        />
      </section>
    </>
  )
}
