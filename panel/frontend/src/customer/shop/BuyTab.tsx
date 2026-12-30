import { useState } from 'react'
import { Btn } from '../kit/Btn'
import { Icon } from '../kit/Icon'
import { Row, Rows } from '../kit/List'
import { Checkout } from './Checkout'
import { headlinePrice, money, periodLabel, perPeriod, planFacts, type OrderRef } from './logic'
import type { PayMethod, Shop } from './schemas'
import css from './Shop.module.css'

// 「买套餐」：套餐列表（kit 的 Rows，一档一行）→ 买多久与付款方式 → 去付款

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
      <div className={`${css.panel} ${css.enter}`}>
        <Btn tone="text" size="sm" className={css.back} onClick={() => setPlanId(null)}>
          ‹ 换个套餐
        </Btn>
        <section className={css.card} aria-label={`买 ${plan.name}`}>
          <div>
            <h2 className={css.h2}>{plan.name}</h2>
            <p className={css.muted}>
              <Facts plan={plan} />
            </p>
          </div>
        </section>
        <Checkout s={s} prices={plan.prices} link="" onOrdered={onOrdered} />
      </div>
    )

  return (
    <Rows aria-label="套餐">
      {shop.plans.map((p) => {
        const head = headlinePrice(p)
        return (
          <Row
            key={p.plan_id}
            className={css.planRow}
            title={p.name}
            sub={<Facts plan={p} />}
            value={
              head && (
                <span className={css.price}>
                  <span className={css.amount}>
                    {money(head.amount)}
                    <span className={css.per}>{perPeriod(head)}</span>
                  </span>
                  <span className={css.from}>{p.prices.length > 1 ? `${p.prices.length} 种时长可选` : head.interval === 'one_time' ? (head.validity_days === null ? '永久有效' : `${head.validity_days} 天有效`) : periodLabel(head)}</span>
                </span>
              )
            }
            onClick={() => setPlanId(p.plan_id)}
          />
        )
      })}
    </Rows>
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
