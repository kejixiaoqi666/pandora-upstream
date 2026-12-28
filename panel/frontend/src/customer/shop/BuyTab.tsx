import { useState } from 'react'
import { Icon } from '../kit/Icon'
import { Checkout } from './Checkout'
import { headlinePrice, money, periodLabel, perPeriod, planFacts, type OrderRef } from './logic'
import type { PayMethod, Shop } from './schemas'
import css from './Shop.module.css'

// 「买套餐」：套餐卡 → 买多久与付款方式 → 去付款

export function BuyTab({ shop, s, onOrdered }: { shop: Shop; s: string; onOrdered: (ref: OrderRef, method: PayMethod) => void }) {
  const [planId, setPlanId] = useState<string | null>(null)
  const plan = shop.plans.find((p) => p.plan_id === planId)

  if (shop.plans.length === 0)
    return (
      <section className={css.card}>
        <h2 className={css.h2}>店主还没上架套餐</h2>
        <p className={css.muted}>过一会儿再来看看。已经有订阅的，可以在「续费」里续。</p>
      </section>
    )

  if (plan)
    return (
      <section className={`${css.card} ${css.enter}`} aria-label={`买 ${plan.name}`}>
        <button type="button" className={css.back} onClick={() => setPlanId(null)}>
          ‹ 换个套餐
        </button>
        <div>
          <h2 className={css.h2}>{plan.name}</h2>
          <Facts plan={plan} />
        </div>
        <Checkout s={s} prices={plan.prices} link="" onOrdered={onOrdered} />
      </section>
    )

  return (
    <ul className={css.plans} aria-label="套餐">
      {shop.plans.map((p) => {
        const head = headlinePrice(p)
        return (
          <li key={p.plan_id}>
            <button type="button" className={css.plan} onClick={() => setPlanId(p.plan_id)}>
              <span className={css.planMain}>
                <span className={css.planName}>{p.name}</span>
                <Facts plan={p} />
              </span>
              {head && (
                <span className={css.planPrice}>
                  <span className={css.amount}>{money(head.amount)}</span>
                  <span className={css.per}>{perPeriod(head)}</span>
                  <span className={css.from}>{p.prices.length > 1 ? `${p.prices.length} 种时长可选` : head.interval === 'one_time' ? (head.validity_days === null ? '永久有效' : `${head.validity_days} 天有效`) : periodLabel(head)}</span>
                </span>
              )}
              <Icon name="chev" size={18} />
            </button>
          </li>
        )
      })}
    </ul>
  )
}

function Facts({ plan }: { plan: Shop['plans'][number] }) {
  const [traffic, devices] = planFacts(plan)
  return (
    <span className={css.facts}>
      <span>
        <Icon name="chart" size={16} />
        {traffic}
      </span>
      <span>
        <Icon name="desk" size={16} />
        {devices}
      </span>
    </span>
  )
}
