import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { isApiError } from '../../../core/api'
import { href, navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Empty, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn, Sticker } from '../../kit'
import { LoadError } from '../common/Blocks'
import { methodKey, usableMethods, usePaymentMethods } from '../common/catalog'
import { Callout, ChoiceList } from '../common/Flow'
import { useHoldings, type Holdings } from '../common/holdings'
import { endsIntent, useIntentKey } from '../common/intent'
import { nodeShopTraffic, useNodeShop, type NodeShopItem } from '../common/nodeShop'
import type { Subscription } from '../common/subscriptions'
import { orderCreatedSchema, PAID_STATUSES, useOrder } from '../common/orders'
import { day, money, periodLabel } from '../common/purchase'
import { pickMethod } from '../common/PayFlow'
import { balanceSplit, expectation, purchaseRefusal, refusalOf, sortTiers, useQuote, type QuoteRow, type RefusalInfo } from '../common/quote'
import { Bill, Refusal } from './Bill'
import css from './Checkout.module.css'
import pay from './Pay.module.css'
import { payCopy, type ConfirmCopy } from './copy'

// ---------------------------------------------------------------------------
// 买（或续）一个独立节点：#/checkout?node=<商品>。报价、余额、付款方式都走和买套餐同一套；
// 不用优惠码；买了加进自己的订阅线路，不能赠送。完成页是 #/checkout/done/<订单>?k=node。
// ---------------------------------------------------------------------------
export function NodeConfirm({ productId, requested }: { productId: string; requested: string | null }) {
  usePageHead('购买独立节点', '/plans')
  const quote = useQuote({ action: 'node', node_product_id: productId })
  const shop = useNodeShop()
  const h = useHoldings()
  const item = shop.data?.find((i) => i.id === productId)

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
    if (isApiError(e, 'conflict') && e.fields.reason === 'need_subscription') {
      return <Empty title="需要先有一份套餐" description={e.message} action={<Btn href={href('/plans')} tone="soft">去选购套餐</Btn>} />
    }
    if (purchaseRefusal(e) === 'order_pending') {
      return (
        <div className={css.page}>
          <Refusal refusal={refusalOf(e, 'order_pending')} onCleared={() => void quote.refetch()} />
        </div>
      )
    }
    if (isApiError(e, 'conflict')) {
      return <Empty title="现在不能买这个节点" description={e.message} action={<Btn href={href('/plans', { kind: 'node' })} tone="soft">回到独立节点</Btn>} />
    }
    if (isApiError(e, 'not_found')) {
      return <Empty title="这个节点已经下架了" description="去看看别的。" action={<Btn href={href('/plans', { kind: 'node' })} tone="soft">回到独立节点</Btn>} />
    }
    return <LoadError error={e} onRetry={() => void quote.refetch()} what="价格" />
  }
  if (quote.data.quotes.length === 0) {
    return <Empty title="暂时没有可买的时长" description="稍后再来看看。" action={<Btn href={href('/plans', { kind: 'node' })} tone="soft">回到独立节点</Btn>} />
  }
  return <NodePriced name={item?.name ?? '独立节点'} item={item} h={h} quote={quote.data} refetch={() => quote.refetch()} requested={requested} />
}

/** 新买（或原来没放进任何一份的续费）能放进的那几份，按商店给的次序（到期晚的在前，第一份是缺省） */
function placeOptions(item: NodeShopItem | undefined, h: Holdings): Subscription[] {
  const subs = h.subs.data ?? []
  return (item?.bind_targets ?? []).flatMap((id) => subs.filter((s) => s.id === id))
}

function pickRow(tiers: readonly QuoteRow[], requested: string | null): QuoteRow {
  return tiers.find((r) => r.price_id === requested) ?? tiers[0]!
}

function NodePriced({
  name,
  item,
  h,
  quote,
  refetch,
  requested,
}: {
  name: string
  item: NodeShopItem | undefined
  h: Holdings
  quote: NonNullable<ReturnType<typeof useQuote>['data']>
  refetch: () => Promise<unknown>
  requested: string | null
}) {
  const api = useApi()
  const client = useQueryClient()
  const intentKey = useIntentKey()
  const tiers = sortTiers(quote.quotes)
  const [priceId, setPriceId] = useState<string | null>(() => pickRow(tiers, requested).price_id)
  const [useBalance, setUseBalance] = useState(true)
  const [methodChoice, setMethodChoice] = useState<string | null>(null)
  const [updated, setUpdated] = useState(false)
  const [priceGone, setPriceGone] = useState(false)
  const [refusal, setRefusal] = useState<RefusalInfo | null>(null)
  const [busy, setBusy] = useState(false)

  const row = pickRow(tiers, priceId)
  const renewal = row.previous_end !== null
  const split = balanceSplit(row, useBalance)
  const methods = usePaymentMethods(split.payable > 0 ? split.payable : undefined)
  const methodList = methods.data ?? []
  const method = pickMethod(methodList, methodChoice ?? '', split.payable)
  const verb = renewal ? '续费' : '购买'
  // 放进哪一份：续费沿用原来那份（后端也这样定，不看请求里的）；新买或原来没放进任何一份的，由用户选，缺省是到期最晚的那份
  const bound = renewal && item?.bound_subscription_id ? (h.subs.data?.find((s) => s.id === item.bound_subscription_id) ?? null) : null
  const choosing = !(renewal && item?.bound_subscription_id)
  const options = choosing ? placeOptions(item, h) : []
  const [placeChoice, setPlaceChoice] = useState<string | null>(null)
  const place = choosing ? (options.find((s) => s.id === placeChoice) ?? options[0] ?? null) : bound
  const placeName = place ? `「${h.naming.sn(place)}」` : null
  const payText = payCopy(quote, row, split, useBalance, verb, usableMethods(methodList, split.payable).map((m) => m.label).join('、'))
  const blocked = payText.tooSmall ? payText.button : payText.needsMethod && !method ? '暂时没有能用的付款方式' : null

  const copy: ConfirmCopy = {
    title: verb,
    item: { name, facts: renewal ? '在原来的到期日上接着算' : placeName ? `放进${placeName}` : '放进你的一份套餐' },
    verb,
    callout: renewal
      ? [`这个节点${placeName ? `放在${placeName}里` : '已经是你的'}，续费后到期日往后顺延，还在这一份，节点和链接都不变。`]
      : [
          `付款后这个节点放进${placeName ?? '你的一份套餐'}，只出现在那一份的链接里，${item && item.traffic_bytes !== null ? `流量单独算：${nodeShopTraffic(item)}` : '用的流量也记在那一份上'}；在 App 里更新一下就能用，到期自动消失。`,
          item && item.traffic_bytes !== null
            ? '本月流量用完只停这个节点，清零后接着用；那一份到期时节点会暂停，到我的套餐里换一份放就能接着用。只能自己用，不能转给别人。'
            : '那一份到期或流量用完时节点会暂停，到我的套餐里换一份放就能接着用。只能自己用，不能转给别人。',
          '独立非独享，套餐之外隔离使用，稳定性有保证。',
        ],
    rows: [
      { k: '节点', v: name },
      ...(placeName ? [{ k: '放进', v: placeName.slice(1, -1) }] : []),
      { k: '时长', v: periodLabel(row.interval, row.interval_count) },
      ...(row.period_end ? [{ k: renewal ? '续到' : '用到', v: day(row.period_end) }] : []),
      { k: '价格', v: money(row.subtotal) },
    ],
    notes: ['购买独立节点暂不支持优惠码。', '已付款不自动退款，需要退款请提交工单。'],
  }

  const create = useMutation({
    mutationFn: ({ body, key }: { body: Record<string, unknown>; key: string }) => api.post('v1/me/node-orders', orderCreatedSchema, { body, idempotencyKey: key }),
  })

  async function submit() {
    if (blocked || !row.price_id) return
    setRefusal(null)
    setPriceGone(false)
    const subscriptionId = choosing && place ? place.id : undefined
    const body: Record<string, unknown> = { price_id: row.price_id, ...expectation(quote, row, split) }
    if (subscriptionId) body.subscription_id = subscriptionId
    if (split.applied > 0) body.use_balance = split.applied
    const toPay = (orderId: string) => navigate(`/checkout/pay/${orderId}`, { query: { k: 'node', m: method ? methodKey(method) : '' } })
    setBusy(true)
    try {
      const intent = { path: 'v1/me/node-orders', body: { price_id: row.price_id, subscription_id: subscriptionId ?? null, use_balance: split.applied } }
      const order = await create.mutateAsync({ body, key: intentKey.keyFor(intent) })
      intentKey.reset()
      void client.invalidateQueries({ queryKey: ['portal'] })
      if (order.status === 'fulfilled') return navigate(`/checkout/done/${order.order_id}`, { query: { k: 'node' } })
      toPay(order.order_id)
    } catch (e) {
      if (endsIntent(e)) intentKey.reset()
      const kind = purchaseRefusal(e)
      if (kind === 'quote_changed') {
        setUpdated(true)
        await refetch()
      } else if (kind === 'price_gone') {
        setPriceGone(true)
        setUpdated(false)
        setPriceId(null)
        await refetch()
      } else {
        setRefusal(refusalOf(e, kind))
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className={css.page} data-screen="confirm-node">
      <div className={css.ck}>
        <div className={css.left}>
          <div className={css.item}>
            <Sticker size="md">{copy.item!.name}</Sticker>
            <small className={css.facts}>{copy.item!.facts}</small>
          </div>
          <Callout id="what-happens">
            {copy.callout.map((line, i) => (
              <p key={i} className={css.line}>
                {line}
              </p>
            ))}
          </Callout>
          {options.length > 1 && (
            <>
              <h3 className={css.h3}>放进哪一份</h3>
              <ChoiceList
                label="放进哪一份"
                selected={place?.id ?? null}
                onSelect={setPlaceChoice}
                items={options.map((s, i) => ({ key: s.id, label: h.naming.sn(s), desc: s.current_period_end ? `${s.plan_name} · ${day(s.current_period_end)} 到期` : s.plan_name, badge: i === 0 ? '到期最晚' : undefined }))}
              />
            </>
          )}
          {tiers.length > 1 && (
            <>
              <h3 className={css.h3}>买多久</h3>
              <div className={css.tiers} role="radiogroup" aria-label="买多久">
                {tiers.map((r) => {
                  const on = r.price_id === row.price_id
                  return (
                    <button key={r.price_id} type="button" role="radio" aria-checked={on} tabIndex={on ? 0 : -1} className={css.tier} onClick={() => setPriceId(r.price_id)} id={`period-${r.price_id}`}>
                      <span className={css.dot} aria-hidden="true" />
                      <b>{periodLabel(r.interval, r.interval_count)}</b>
                      <small>{r.period_end ? `到 ${day(r.period_end)}` : ''}</small>
                      <span className={css.tierPrice}>{money(r.subtotal)}</span>
                    </button>
                  )
                })}
              </div>
            </>
          )}
          <ul className={css.notes}>
            {copy.notes.map((n, i) => (
              <li key={i}>{typeof n === 'string' ? n : `${n.b}${n.rest}`}</li>
            ))}
          </ul>
        </div>
        <Bill
          copy={copy}
          pay={payText}
          coupon={null}
          onUseBalance={setUseBalance}
          amount={split.payable}
          methods={methods}
          methodChoice={methodChoice}
          onMethodChoice={setMethodChoice}
          refusal={refusal}
          onRefusalCleared={() => setRefusal(null)}
          updated={updated}
          priceGone={priceGone}
          busy={busy}
          blocked={blocked}
          onSubmit={() => void submit()}
        />
      </div>
    </div>
  )
}

/** 完成页（#/checkout/done/<订单>?k=node）：付款结果 3 秒查一次、最多 2 分钟；成功后说明节点已加进订阅 */
export function NodeDone({ orderId }: { orderId: string }) {
  usePageHead('完成', '/plans')
  const [timedOut, setTimedOut] = useState(false)
  const order = useOrder(orderId, timedOut ? false : 3000)
  const client = useQueryClient()
  const h = useHoldings()
  const paid = order.data !== undefined && PAID_STATUSES.has(order.data.status)
  useEffect(() => {
    const timer = setTimeout(() => setTimedOut(true), 120_000)
    return () => clearTimeout(timer)
  }, [])
  useEffect(() => {
    if (paid) void client.invalidateQueries({ queryKey: ['portal'] })
  }, [paid, client])

  if (order.isPending) return <Skeleton height={220} />
  if (order.isError) return <LoadError error={order.error} onRetry={() => void order.refetch()} what="订单" />
  const o = order.data
  if (!paid) {
    const closed = o.status === 'cancelled' || o.status === 'expired'
    return (
      <div className={pay.card}>
        <Empty
          bare
          title={closed ? '这单没有付成' : timedOut ? '还没收到付款结果' : '正在确认付款结果…'}
          description={closed ? '订单已经取消了，没有扣钱；如果已付款，钱会进你的钱包余额。' : timedOut ? '如果已经付了，过一会儿在订单里看看；30 分钟内没付会自动取消，不会扣钱。' : '付完一般几秒就到，这一页会自己更新。'}
          action={<Btn href={href(closed ? '/plans' : `/orders/${orderId}`)} tone="soft">{closed ? '回到选购' : '去订单里看看'}</Btn>}
        />
      </div>
    )
  }
  const into = o.subscription_id ? h.subs.data?.find((s) => s.id === o.subscription_id) : undefined
  return (
    <div className={pay.card}>
      <Empty
        bare
        title={into ? `节点已放进「${h.naming.sn(into)}」` : '节点已放进你的套餐'}
        description={`在${into && h.naming.multi ? `用「${h.naming.sn(into)}」的` : ''} App 里点一次更新，就能看到这个节点，用的流量也记在这一份上。到期后会自动消失，想继续用到期前续费就行。`}
        action={<Btn href={href('/subs')} tone="primary">回到我的套餐</Btn>}
      />
    </div>
  )
}
