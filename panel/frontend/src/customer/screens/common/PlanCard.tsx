import type { ReactNode } from 'react'
import { formatMbps } from '../../../core/format'
import { RichText } from '../../../ui'
import { gb, headlinePrice, periodOf, periodUnit, sortPrices, trafficPeriodWord, type PeriodKey, type Plan } from './catalog'
import { OfferCard, type OfferBadge, type OfferFact } from './OfferCard'
import { moneyShort } from './purchase'

const PERIOD_NAMES: Readonly<Record<string, string>> = {
  '1m': '月付',
  '3m': '季付',
  '6m': '半年付',
  '12m': '年付',
  '24m': '两年付',
  '36m': '三年付',
}

/** 付款时长的叫法：月付、季付、半年付、年付…（选购页分段与价格下的小字）；非常规组合退回价签单位 */
export const periodName = (key: PeriodKey): string => PERIOD_NAMES[key] ?? (periodUnit(key).replace(/^\/\s*/, '') || key)

/** 价格下的小字：除 shownKey 以外的各档，如「季付 ¥79 · 年付 ¥299」；没有别的档为 null */
export function otherPrices(plan: Pick<Plan, 'prices'>, shownKey: PeriodKey): string | null {
  const rest = sortPrices(plan.prices).filter((p) => periodOf(p) !== shownKey)
  return rest.length ? rest.map((p) => `${periodName(periodOf(p))} ${moneyShort(p.unit_amount)}`).join(' · ') : null
}

export type PlanFactKey = 'traffic' | 'validity' | 'devices' | 'throttle' | 'reset'

/** 套餐的要点（流量、有效期、设备、限速、重置），交给选购卡画成对勾列表；skip 里的不写（已写在价格下小字里的） */
export function planFacts(plan: Plan, skip: readonly PlanFactKey[] = []): OfferFact[] {
  const skipSet = new Set(skip)
  const items: { key: PlanFactKey; content: ReactNode }[] = []

  if (!skipSet.has('traffic')) {
    const word = plan.kind === 'one_time' ? '共' : trafficPeriodWord(plan)
    items.push({
      key: 'traffic',
      content:
        plan.traffic_bytes === null ? (
          <span>
            <b>不限</b>流量
          </span>
        ) : (
          <span>
            {word} <b>{gb(plan.traffic_bytes)}</b> 流量
          </span>
        ),
    })
  }

  if (!skipSet.has('validity') && plan.kind === 'one_time') {
    const head = headlinePrice(plan)
    items.push({
      key: 'validity',
      content:
        !head || head.validity_days === null ? (
          <span>
            <b>永久</b>有效
          </span>
        ) : (
          <span>
            有效 <b>{head.validity_days} 天</b>
          </span>
        ),
    })
  }

  if (!skipSet.has('devices')) {
    items.push({
      key: 'devices',
      content:
        plan.max_devices !== null ? (
          <span>
            <b>{plan.max_devices} 台</b>设备同时用
          </span>
        ) : (
          <span>
            设备数<b>不限</b>
          </span>
        ),
    })
  }

  if (!skipSet.has('throttle')) {
    items.push({
      key: 'throttle',
      content:
        plan.throttle_kbps === null ? (
          <span>不限速</span>
        ) : (
          <span>
            限速 <b>{formatMbps(plan.throttle_kbps)}</b>
          </span>
        ),
    })
  }

  if (!skipSet.has('reset') && plan.reset !== null) {
    items.push({
      key: 'reset',
      content:
        plan.reset.limit !== null ? (
          <span>
            流量重置 <b>{moneyShort(plan.reset.price)}</b> / 次，{trafficPeriodWord(plan)} <b>{plan.reset.limit} 次</b>
          </span>
        ) : (
          <span>
            流量重置 <b>{moneyShort(plan.reset.price)}</b> / 次，<b>不限</b>次数
          </span>
        ),
    })
  }

  return items
}

export interface PlanCardProps {
  plan: Plan
  badge?: OfferBadge | null
  current?: boolean
  action: ReactNode
  note?: ReactNode
  factsNote?: ReactNode
  /** 卡上显示的价（选购页按付款时长换档）；不给就是主价格，小字列其余时长 */
  pricing?: { amount: number | null; unit: string; alt: ReactNode; save?: string | null }
  /** 要点里不写的项（已写在价格下小字里的，如一次性的有效期） */
  factsSkip?: readonly PlanFactKey[]
}

/** 主价格与其余各档 */
function defaultPricing(plan: Plan): NonNullable<PlanCardProps['pricing']> {
  const head = headlinePrice(plan)
  if (plan.kind === 'one_time') return { amount: head?.unit_amount ?? null, unit: '/ 一次', alt: null }
  if (!head) return { amount: null, unit: '', alt: null }
  return { amount: head.unit_amount, unit: periodUnit(periodOf(head)), alt: otherPrices(plan, periodOf(head)) }
}

/** 套餐卡：选购卡套上套餐的价格与要点（选购页、「再买一份」页） */
export function PlanCard({ plan, badge, current, action, note, factsNote, pricing = defaultPricing(plan), factsSkip }: PlanCardProps) {
  return (
    <OfferCard
      id={`plan-${plan.id}`}
      title={plan.name}
      badge={badge}
      description={plan.description ? <RichText source={plan.description} /> : null}
      price={{ amount: pricing.amount === null ? null : moneyShort(pricing.amount).replace(/^¥/, ''), unit: pricing.unit }}
      alt={pricing.alt}
      save={pricing.save}
      facts={planFacts(plan, factsSkip)}
      factsNote={factsNote}
      action={action}
      note={note}
      current={current}
    />
  )
}
