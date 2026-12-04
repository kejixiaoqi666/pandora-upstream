import { Btn } from '../../kit'
import { devicesText, gb, headlinePrice, type Plan } from '../common/catalog'
import type { Holdings } from '../common/holdings'
import { PlanCard, PlanFacts } from '../common/PlanCard'
import { moneyShort } from '../common/purchase'
import { cardBadge, planCardView } from './labels'
import { PickList } from './PickList'
import css from './Plans.module.css'

/** 价格下的小字：有效期 */
const validityText = (plan: Plan) => {
  const days = headlinePrice(plan)?.validity_days ?? null
  return days === null ? '永久有效' : `有效 ${days} 天`
}

/** 一次性套餐：与按时间同一种卡片（桌面三列、手机单选展开），价格下写有效期 */
export function OnceList({ plans, h }: { plans: readonly Plan[]; h: Holdings }) {
  const rows = plans.map((plan) => ({ plan, v: planCardView(plan, h.held, h.naming), price: headlinePrice(plan) }))
  const button = (r: (typeof rows)[number], id: string) => (
    <Btn href={r.v.href} tone={r.v.primary ? 'primary' : 'soft'} full id={id} aria-label={`${r.v.label}${r.plan.name}`}>
      {r.v.label}
    </Btn>
  )
  const open = rows.find((r) => r.v.current) ?? rows.find((r) => r.plan.recommended) ?? rows[0]

  return (
    <>
      <div className={css.plans}>
        {rows.map((r) => (
          <PlanCard
            key={r.plan.id}
            plan={r.plan}
            badge={cardBadge(r.v.tag)}
            current={r.v.current}
            pricing={{ amount: r.price?.unit_amount ?? null, unit: '/ 一次', alt: validityText(r.plan) }}
            factsSkip={['validity']}
            action={button(r, `btn-plan-${r.plan.id}`)}
            note={r.v.note}
          />
        ))}
      </div>
      <PickList
        defaultOpen={open?.plan.id ?? null}
        items={rows.map((r) => ({
          id: r.plan.id,
          title: r.plan.name,
          badge: cardBadge(r.v.tag),
          short: `${r.plan.traffic_bytes === null ? '不限流量' : gb(r.plan.traffic_bytes)} · ${devicesText(r.plan.max_devices)}`,
          amount: r.price ? moneyShort(r.price.unit_amount) : '—',
          unit: '/ 一次',
          current: r.v.current,
          body: (
            <>
              <p className={css.pkAlt}>{validityText(r.plan)}</p>
              <PlanFacts plan={r.plan} skip={['traffic', 'validity', 'devices']} />
              <div className={css.pkAct}>{button(r, `btn-pick-${r.plan.id}`)}</div>
              {r.v.note && <p className={css.pkNote}>{r.v.note}</p>}
            </>
          ),
        }))}
      />
    </>
  )
}
