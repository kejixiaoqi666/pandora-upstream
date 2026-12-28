import { RefreshIcon, Tick02Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { errorRef, failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Money, QueryView, Skeleton, Tag, Time, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { CopyButton, DetailPage, Row, RowList, SectionTitle, SideFact, SideFacts } from '../../kit'
import { useInvalidateUsers } from '../users/queries'
import { CancelDialog, MarkPaidDialog } from './OrderActions'
import { orderQueriedSchema, useInvalidateBilling, useOrder, useOrderPayments, type OrderDetail } from './queries'
import css from './Orders.module.css'
import {
  canCancel,
  canMarkPaid,
  canQueryChannel,
  orderAmountFacts,
  orderMeta,
  orderBasicFacts,
  orderTimeFacts,
  paymentLines,
  queriedView,
} from './logic'
import { orderStatusView } from './order-view'

/** 订单详情（样稿 .dpage[data-dfor="orders"]）：整页 /billing/orders/<id>；工单里点关联订单时放进抽屉，不给 back */
export function OrderPage({
  id,
  back,
  now,
}: {
  id: string
  back?: { href: string; label: string }
  now: Date
}) {
  const q = useOrder(id)

  if (!q.data) {
    return (
      <DetailPage back={back} title="订单">
        <QueryView query={q} rows={6} empty={null}>{() => null}</QueryView>
      </DetailPage>
    )
  }

  return <OrderView key={`${q.data.id}:${q.data.state_version}`} o={q.data} back={back} now={now} />
}

function OrderView({
  o,
  back,
  now,
}: {
  o: OrderDetail
  back?: { href: string; label: string }
  now: Date
}) {
  const [cancelling, setCancelling] = useState(false)
  const [marking, setMarking] = useState(false)
  const cancellable = canCancel(o)
  const markable = canMarkPaid(o)
  const status = orderStatusView(o, now)

  const actions =
    cancellable || markable
      ? (
          <>
            {cancellable && (
              <Button variant="danger" size="sm" onClick={() => setCancelling(true)}>
                取消订单
              </Button>
            )}
            {markable && (
              <Button variant="primary" size="sm" icon={Tick02Icon} onClick={() => setMarking(true)}>
                标记已支付
              </Button>
            )}
          </>
        )
      : undefined

  return (
    <>
      <DetailPage
        back={back}
        stacked={!back}
        title={
          <span className="inline-flex flex-wrap items-center gap-2">
            <span className={css.mono}>{o.order_no}</span>
            <CopyButton value={o.order_no} label="复制订单号" />
          </span>
        }
        meta={
          <>
            <Tag tone={status.tone}>{status.label}</Tag>
            <span>{orderMeta(o, now)}</span>
          </>
        }
        actions={actions}
        side={<OrderSide o={o} now={now} />}
      >
        <section>
          <SectionTitle>金额</SectionTitle>
          <AmountCard o={o} />
        </section>
        <PaymentsSection o={o} />
      </DetailPage>
      <CancelDialog o={o} open={cancelling && cancellable} onClose={() => setCancelling(false)} />
      <MarkPaidDialog o={o} open={marking && markable} onClose={() => setMarking(false)} />
    </>
  )
}

/** 金额照收据的样子排：买了什么打头，减掉的逐行写，应付压在最后 */
function AmountCard({ o }: { o: OrderDetail }) {
  const facts = orderAmountFacts(o)
  const [head, ...rest] = facts
  return (
    <dl data-slot="order-amount" className="m-0 flex flex-col gap-2 rounded-lg border border-border bg-card px-4 py-3 text-body">
      <AmountLine k={head![0]} v={head![1]} />
      {/* 只有一项时上面那行已经写了它 */}
      {o.items.length > 1 && o.items.map((i) => <AmountLine key={i.id} k={`${i.plan_name ?? i.product_name} × ${i.quantity}`} v={formatMoney(i.line_amount)} muted />)}
      {rest.map(([k, v]) =>
        k === '应付' ? (
          <div key={k} className="mt-1 flex items-baseline justify-between gap-4 border-t border-border pt-3">
            <dt className="font-semibold">{k}</dt>
            <dd className="m-0 text-figure tabular-nums">{v}</dd>
          </div>
        ) : (
          <AmountLine key={k} k={k} v={v} muted />
        ),
      )}
    </dl>
  )
}

function AmountLine({ k, v, muted = false }: { k: string; v: string; muted?: boolean }) {
  return (
    <div className={muted ? 'flex justify-between gap-4 text-muted-foreground' : 'flex justify-between gap-4'}>
      <dt className="min-w-0 break-words">{k}</dt>
      <dd className="m-0 shrink-0 tabular-nums">{v}</dd>
    </div>
  )
}

/** 右栏：是谁的单、从哪来、什么时候 */
function OrderSide({ o, now }: { o: OrderDetail; now: Date }) {
  return (
    <SideFacts label="订单信息">
      {orderBasicFacts(o).map((f) => (
        <SideFact key={f.k} label={f.k}>
          <span className="break-words">{f.userLink ? <a href={href(`/users/list/${encodeURIComponent(o.user_id)}`)}>{f.v}</a> : f.v}</span>
        </SideFact>
      ))}
      {orderTimeFacts(o, now).map((f) => (
        <SideFact key={f.k} label={f.k}>
          <span className={css.num}>{f.v}</span>
          {f.hint != null && <span className={css.muted}> · {f.hint}</span>}
        </SideFact>
      ))}
    </SideFacts>
  )
}

function PaymentsSection({ o }: { o: OrderDetail }) {
  const q = useOrderPayments(o.id)
  // 读取失败有排障编号就带上（与 ui/QueryView 同口径，不分 4xx / 5xx）
  const ref = errorRef(q.error)
  return (
    <section>
      <SectionTitle>支付记录</SectionTitle>
      {q.isPending ? (
        <Skeleton height={44} />
      ) : q.isError ? (
        <span className={css.muted}>{isApiError(q.error, 'not_found') ? '记录不存在' : `读取失败：${q.error.message}${ref ? `（排障编号 ${ref}）` : ''}`}</span>
      ) : paymentLines(q.data).length === 0 ? (
        <p className={css.muted}>尚无支付尝试</p>
      ) : (
        <RowList label="支付记录">
          {paymentLines(q.data).map((l) => (
            <Row
              key={l.key}
              title={l.channel}
              meta={<span className={css.mono} title={l.ref}>{l.ref}</span>}
              extra={
                <span className="inline-flex flex-wrap items-center gap-2">
                  <Tag tone={l.tone}>{l.label}</Tag>
                  <Time at={l.at} variant="absolute" className={css.small} />
                </span>
              }
              value={
                <span className={css.num}>
                  <Money minor={l.amount} />
                  {l.surcharge ? <small className={css.muted}>（含手续费 <Money minor={l.surcharge} />）</small> : null}
                </span>
              }
            />
          ))}
        </RowList>
      )}
      {canQueryChannel(o) && <QueryChannel o={o} />}
    </section>
  )
}

function QueryChannel({ o }: { o: OrderDetail }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const invalidateUsers = useInvalidateUsers()
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<{ tone: string; text: string } | null>(null)

  const run = async () => {
    setBusy(true)
    try {
      const r = await api.post(`v1/orders/${encodeURIComponent(o.id)}/query`, orderQueriedSchema, {
        idempotencyKey: intent.keyFor([o.id, 'query']),
      })
      intent.reset()
      const view = queriedView(r)
      setResult(view)
      if (r.reconciled) {
        toast(view.text)
        void invalidate()
        void invalidateUsers()
      }
    } catch (e) {
      setResult({ tone: 'danger', text: `查单失败：${failureText(e, '请稍后重试')}` })
      fail(e, { intent })
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="mt-3 flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-3">
        <Button size="sm" icon={RefreshIcon} busy={busy} onClick={() => void run()}>
          向渠道查单
        </Button>
        <span className={css.small}>用户说付了却没到账时用；查到已付款会自动入账</span>
      </div>
      {result != null && (
        <p role="status" className={css[`tone_${result.tone}`]}>
          {result.text}
        </p>
      )}
    </div>
  )
}
