import { Btn } from '../../kit'
import { devicesText, planTraffic, type PeriodKey, type Plan } from '../common/catalog'
import type { Holdings } from '../common/holdings'
import { PlanCard, PlanFacts } from '../common/PlanCard'
import { moneyShort } from '../common/purchase'
import { cardBadge, cardPrice, planCardView } from './labels'
import { PickList } from './PickList'
import css from './Plans.module.css'

/**
 * 按时间的套餐：桌面三列卡片、手机单选展开列表。卡上的价随付款时长分段（period）换档，
 * 按钮带 &price=<这一档>，确认页据此预选买多久。
 */
export function TimeList({ plans, h, period }: { plans: readonly Plan[]; h: Holdings; period: PeriodKey | null }) {
  const rows = plans.map((plan) => {
    const cp = cardPrice(plan, period)
    return { plan, cp, v: planCardView(plan, h.held, h.naming, undefined, cp.price) }
  })
  const button = (r: (typeof rows)[number], id: string) => (
    <Btn href={r.v.href} tone={r.v.primary ? 'primary' : 'soft'} full id={id} aria-label={`${r.v.cta}${r.plan.name}`}>
      {r.v.cta}
    </Btn>
  )
  const open = rows.find((r) => r.v.current) ?? rows.find((r) => r.plan.recommended) ?? rows[0]

  return (
    <>
      <div className={css.plans}>
        {rows.map((r) => (
          <PlanCard
            key={r.plan.id}
            plan={r.v.shown}
            badge={cardBadge(r.v.tag)}
            current={r.v.current}
            pricing={{ amount: r.cp.price?.unit_amount ?? null, unit: r.cp.unit, alt: r.cp.alt }}
            factsNote={r.v.nextUsage}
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
          short: `${planTraffic(r.v.shown)} · ${devicesText(r.v.shown.max_devices)}`,
          amount: r.cp.price ? moneyShort(r.cp.price.unit_amount) : '—',
          unit: r.cp.unit,
          current: r.v.current,
          body: (
            <>
              {r.cp.alt && <p className={css.pkAlt}>{r.cp.alt}</p>}
              <PlanFacts plan={r.v.shown} skip={['traffic', 'devices']} />
              {r.v.nextUsage && <p className={css.pkNote}>{r.v.nextUsage}</p>}
              <div className={css.pkAct}>{button(r, `btn-pick-${r.plan.id}`)}</div>
              {r.v.note && <p className={css.pkNote}>{r.v.note}</p>}
            </>
          ),
        }))}
      />
    </>
  )
}
