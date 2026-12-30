import { useState } from 'react'
import { Btn } from '../kit/Btn'
import { SectionTitle } from '../kit/List'
import { call, keepKey, newKey, ShopError } from './api'
import { defaultMethod, methodKey, monthly, money, periodLabel, saveOrder, type OrderRef } from './logic'
import { Err, MethodPicker, Option, Options, usePayMethods } from './parts'
import { createdSchema, type PayMethod, type ShopPrice } from './schemas'
import css from './Shop.module.css'

// 买多久 + 付款方式 + 去付款：新买（link 为空）与续费共用。下单成功就交给订单页去发起支付。

interface Props {
  s: string
  prices: readonly ShopPrice[]
  /** 续费的订阅链接；新买为空串 */
  link: string
  onOrdered: (ref: OrderRef, method: PayMethod) => void
}

export function Checkout({ s, prices, link, onOrdered }: Props) {
  const [priceId, setPriceId] = useState(() => (prices.find((p) => p.interval === 'month' && p.interval_count === 1) ?? prices[0])?.price_id ?? '')
  const price = prices.find((p) => p.price_id === priceId) ?? prices[0]
  const amount = price?.amount ?? 0
  const methods = usePayMethods(s, amount)
  const [picked, setPicked] = useState<string | null>(null)
  const method = methods.rows?.find((m) => methodKey(m) === picked && !(amount < m.min_amount)) ?? (methods.rows ? defaultMethod(methods.rows, amount) : null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<string | null>(null)
  // 一次下单意图一把键：断网重试用同一把，换了档位或付款方式、成功或被拒都换新的
  const [key, setKey] = useState<string | null>(null)

  if (!price) return null
  const total = method?.total ?? amount

  async function order() {
    if (!price || !method) return
    const k = key ?? newKey()
    setKey(k)
    setBusy(true)
    setErr(null)
    try {
      const c = await call('/v1/shop/orders', createdSchema, { method: 'POST', body: { s, price_id: price.price_id, link }, idempotencyKey: k })
      saveOrder({ id: c.order_id, token: c.token, s, order_no: c.order_no, plan_name: c.plan_name, amount: c.amount, kind: c.kind, at: new Date().toISOString(), status: 'pending' })
      setKey(null)
      onOrdered({ id: c.order_id, token: c.token }, method)
    } catch (e) {
      if (!keepKey(e)) setKey(null)
      setErr(e instanceof ShopError ? e.message : '下单没成功，请再试一次')
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <SectionTitle as="h3">买多久</SectionTitle>
      <Options label="买多久">
        {prices.map((p) => {
          const per = monthly(p)
          return (
            <Option
              key={p.price_id}
              checked={p.price_id === price.price_id}
              title={periodLabel(p)}
              sub={per !== null ? `合 ${money(per)}/月` : undefined}
              value={money(p.amount)}
              onPick={() => {
                setPriceId(p.price_id)
                setKey(null)
                setErr(null)
              }}
            />
          )
        })}
      </Options>

      <SectionTitle as="h3">付款方式</SectionTitle>
      <MethodPicker
        {...methods}
        amount={amount}
        value={method}
        onChange={(m) => {
          setPicked(methodKey(m))
          setKey(null)
          setErr(null)
        }}
      />

      <section className={css.card} aria-label="合计">
        <div className={css.total}>
          <span className={css.muted}>{link ? '续费' : '实付'}</span>
          <span key={total} className={`${css.totalAmount} ${css.enter}`}>
            {money(total)}
          </span>
        </div>
        <Err text={err} />
        <Btn tone="hot" full busy={busy} disabled={!method} onClick={() => void order()}>
          {err ? '重试' : `去付款 ${money(total)}`}
        </Btn>
      </section>
    </>
  )
}
