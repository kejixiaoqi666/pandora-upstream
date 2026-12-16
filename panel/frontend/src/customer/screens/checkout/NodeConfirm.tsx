import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState, type KeyboardEvent } from 'react'
import { isApiError } from '../../../core/api-error'
import { href, navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Empty, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn, Sticker } from '../../kit'
import { LoadError } from '../common/Blocks'
import { methodRows, paymentQuery, usableMethods, usePaymentMethods } from '../common/catalog'
import { Callout, ChoiceList } from '../common/Flow'
import { useHoldings, type Holdings } from '../common/holdings'
import { endsIntent, recallPayable, useIntentKey } from '../common/intent'
import { useNodeShop, type NodeShopItem } from '../common/node-shop'
import { orderCreatedSchema, useOrderPayable } from '../common/orders'
import { money, periodLabel } from '../common/purchase'
import { pickMethod } from '../common/PayMethodPicker'
import { balanceSplit, expectation, purchaseRefusal, refusalOf, sortTiers, useQuote, type Quote, type QuoteRow, type RefusalInfo } from '../common/quote'
import type { Subscription } from '../common/subscriptions'
import { Bill, NoteLine, Refusal, type Updated } from './Bill'
import css from './Checkout.module.css'
import { payCopy } from './copy'
import { intentOf, placedOrders } from './logic'
import { nodeConfirmCopy } from './node-copy'
import { doneQuery } from './result-copy'
import { ReportNotice } from '../../../shell/ReportNotice'

// ---------------------------------------------------------------------------
// 买（或续）一个独立节点：#/checkout?node=<商品>[&price=]。报价（action=node）、余额、付款方式与买套餐同一套，
// 不收优惠码；建单 POST v1/me/node-orders（幂等 node_order_create），完成页 #/checkout/done/<订单>?k=node。
// ---------------------------------------------------------------------------
const back = () => href('/plans', { kind: 'node' })

export function NodeConfirm({ productId, requested }: { productId: string; requested: string | null }) {
  // 建单期间与下单之后不再报价（见 useQuote 的 paused）
  const [placing, setPlacing] = useState(false)
  const quote = useQuote({ action: 'node', node_product_id: productId }, placing)
  const shop = useNodeShop()
  const h = useHoldings()
  const item = shop.data?.find((i) => i.id === productId)
  const renewal = quote.data?.quotes[0]?.previous_end != null
  usePageHead(renewal ? '续费独立节点' : '买独立节点', '/plans')

  if (quote.isPending || shop.isPending || h.subs.isPending) {
    return (
      <div className={css.ck} aria-busy="true">
        <Skeleton height={320} />
        <Skeleton height={320} />
      </div>
    )
  }
  if (quote.isError) {
    const e = quote.error
    if (purchaseRefusal(e) === 'order_pending') {
      return (
        <div className={css.page}>
          <Refusal refusal={refusalOf(e, 'order_pending')} onCleared={() => void quote.refetch()} />
        </div>
      )
    }
    // 没有生效的订阅（fields.reason = need_subscription）与其他不能买的情形：原话显示
    if (isApiError(e, 'conflict')) {
      const needSub = e.fields.reason === 'need_subscription'
      return (
        <Empty
          title={needSub ? '先要有一份在用的订阅' : '现在不能买这个节点'}
          description={e.message}
          action={<Btn href={needSub ? href('/plans') : back()} tone="soft">{needSub ? '去选购套餐' : '看看别的节点'}</Btn>}
        />
      )
    }
    if (isApiError(e, 'not_found')) {
      return <Empty title="这个节点已经下架了" description="去看看别的节点。" action={<Btn href={back()} tone="soft">看看别的节点</Btn>} />
    }
    return <LoadError error={e} onRetry={() => void quote.refetch()} what="价格" />
  }
  if (quote.data.quotes.length === 0) {
    return (
      <>
        <ReportNotice kind="node.no_prices" />
        <Empty title="暂时没有可买的时长" description="稍后再来看看。" action={<Btn href={back()} tone="soft">看看别的节点</Btn>} />
      </>
    )
  }
  return <NodePriced item={item} h={h} quote={quote.data} refetch={() => quote.refetch()} onPlacing={setPlacing} requested={requested} />
}

/** 新买时能放进的几份，按商店给的次序（第一份是缺省） */
function placeOptions(item: NodeShopItem | undefined, h: Holdings): Subscription[] {
  const subs = h.subs.data ?? []
  return (item?.bind_targets ?? []).flatMap((id) => subs.filter((s) => s.id === id))
}

function NodePriced({
  item,
  h,
  quote,
  refetch,
  onPlacing,
  requested,
}: {
  item: NodeShopItem | undefined
  h: Holdings
  quote: Quote
  refetch: () => Promise<unknown>
  onPlacing: (placing: boolean) => void
  requested: string | null
}) {
  const api = useApi()
  const client = useQueryClient()
  const payable = useOrderPayable()
  const intentKey = useIntentKey()
  const tiers = sortTiers(quote.quotes)
  const [priceId, setPriceId] = useState<string | null>(() => (tiers.find((r) => r.price_id === requested) ?? tiers[0]!).price_id)
  const [useBalance, setUseBalance] = useState(true)
  const [methodChoice, setMethodChoice] = useState<string | null>(null)
  const [placeChoice, setPlaceChoice] = useState<string | null>(null)
  const [updated, setUpdated] = useState<Updated>(null)
  const [refusal, setRefusal] = useState<RefusalInfo | null>(null)
  const [busy, setBusy] = useState(false)

  const row: QuoteRow = tiers.find((r) => r.price_id === priceId) ?? tiers[0]!
  const renewal = row.previous_end !== null
  // 放进哪一份：续费沿用原来那份（后端也这样定）；新买或原来没放的，由用户选，缺省是商店给的第一份
  const bound = renewal && item?.bound_subscription_id ? (h.subs.data?.find((s) => s.id === item.bound_subscription_id) ?? null) : null
  const choosing = bound === null
  const options = choosing ? placeOptions(item, h) : []
  const place = choosing ? (options.find((s) => s.id === placeChoice) ?? options[0] ?? null) : bound
  const name = item?.name ?? '独立节点'
  const copy = nodeConfirmCopy({ item, name, row, place, naming: h.naming, now: new Date() })
  const split = balanceSplit(row, useBalance)
  const methods = usePaymentMethods(split.payable > 0 ? split.payable : undefined)
  const methodList = methods.data ?? []
  const method = pickMethod(methodList, methodChoice ?? '', split.payable)
  const pay = payCopy(quote, row, split, useBalance, copy.verb, methodRows(usableMethods(methodList, split.payable)).map((m) => m.label).join('、'))
  const blocked = pay.tooSmall ? pay.button : choosing && !place ? '先要有一份在用的订阅' : pay.needsMethod && !method ? '请选择付款方式' : null

  const create = useMutation({
    mutationFn: ({ body, key }: { body: Record<string, unknown>; key: string }) => api.post('v1/me/node-orders', orderCreatedSchema, { body, idempotencyKey: key }),
  })

  async function submit() {
    if (blocked) return
    setRefusal(null)
    const body: Record<string, unknown> = { price_id: row.price_id, ...expectation(quote, row, split) }
    if (split.applied > 0) body.use_balance = split.applied
    if (choosing && place) body.subscription_id = place.id
    const request = { path: 'v1/me/node-orders', body }
    const intent = intentOf(request)
    const ctx = doneQuery({ kind: 'node', subId: place?.id ?? null, was: row.previous_end, oldPlan: null, refund: 0, waived: 0, revive: false, stackBytes: 0, until: row.period_end })
    const toPay = (orderId: string) => navigate(`/checkout/pay/${orderId}`, { query: { ...ctx, ...paymentQuery(method) } })
    setBusy(true)
    try {
      const again = await recallPayable(placedOrders, intent, (p) => payable(p.orderId))
      if (again) return toPay(again.orderId)
      onPlacing(true)
      const order = await create.mutateAsync({ body, key: intentKey.keyFor(request) })
      intentKey.reset()
      void client.invalidateQueries({ queryKey: ['customer'] })
      if (order.status === 'fulfilled') return navigate(`/checkout/done/${order.order_id}`, { query: ctx })
      placedOrders.remember(intent, { orderId: order.order_id })
      toPay(order.order_id)
    } catch (e) {
      onPlacing(false)
      if (endsIntent(e)) intentKey.reset()
      const kind = purchaseRefusal(e)
      if (kind === 'quote_changed' || kind === 'price_gone') {
        if (kind === 'price_gone') setPriceId(null)
        setUpdated(kind === 'price_gone' ? 'price' : 'amount')
        void client.invalidateQueries({ queryKey: ['customer'] })
        await refetch()
      } else {
        setRefusal(refusalOf(e, kind))
      }
    } finally {
      setBusy(false)
    }
  }

  // 买多久是 radiogroup：方向键换档（与买套餐的确认页同样的键盘操作）
  const onTierKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const step = e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1 : e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 0
    if (step === 0) return
    e.preventDefault()
    const cur = Math.max(0, tiers.findIndex((r) => r.price_id === row.price_id))
    const next = (cur + step + tiers.length) % tiers.length
    setPriceId(tiers[next]!.price_id)
    e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus()
  }

  return (
    <div className={css.page} data-screen="confirm-node">
      <div className={css.ck}>
        <div className={css.left}>
          <div className={css.item}>
            <Sticker size="md">{copy.item!.name}</Sticker>
            <small className={css.facts}>{copy.item!.facts}</small>
            {copy.item!.pill && <span className={css.pill2}>{copy.item!.pill}</span>}
          </div>
          <Callout id="what-happens">
            {copy.callout.map((line, i) => (
              <p key={i} className={css.line}>
                {line}
              </p>
            ))}
          </Callout>
          {choosing && options.length > 1 && (
            <>
              <h3 className={css.h3}>放进哪一份订阅</h3>
              <ChoiceList
                label="放进哪一份订阅"
                selected={place?.id ?? null}
                onSelect={setPlaceChoice}
                items={options.map((s) => ({ key: s.id, label: h.naming.dn(s), desc: s.plan_name }))}
              />
            </>
          )}
          {tiers.length > 1 && (
            <>
              <h3 className={css.h3}>买多久</h3>
              <div className={css.tiers} role="radiogroup" aria-label="买多久" onKeyDown={onTierKeyDown}>
                {tiers.map((r) => {
                  const on = r.price_id === row.price_id
                  return (
                    <button
                      key={r.price_id}
                      type="button"
                      role="radio"
                      aria-checked={on}
                      tabIndex={on ? 0 : -1}
                      className={css.tier}
                      onClick={() => setPriceId(r.price_id)}
                      id={`period-${r.price_id}`}
                    >
                      <b>{periodLabel(r.interval, r.interval_count)}</b>
                      <small />
                      <span className={css.tierPrice}>{money(r.subtotal)}</span>
                    </button>
                  )
                })}
              </div>
            </>
          )}
          <ul className={css.notes}>
            {copy.notes.map((n, i) => (
              <li key={i} className={i === 0 && row.renewal_needs_plan ? css.warn : undefined}>
                <NoteLine note={n} />
              </li>
            ))}
          </ul>
        </div>
        <Bill
          copy={copy}
          pay={pay}
          coupon={null}
          onUseBalance={setUseBalance}
          amount={split.payable}
          methods={methods}
          methodChoice={methodChoice}
          onMethodChoice={setMethodChoice}
          refusal={refusal}
          onRefusalCleared={() => setRefusal(null)}
          updated={updated}
          busy={busy}
          blocked={blocked}
          onSubmit={() => void submit()}
        />
      </div>
    </div>
  )
}
