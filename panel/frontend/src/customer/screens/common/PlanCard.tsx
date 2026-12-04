import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { Eyebrow, Icon, Num, cx } from '../../kit'
import { RichText } from '../../../ui'
import { gb, headlinePrice, periodOf, periodUnit, sortPrices, trafficPeriodWord, type PeriodKey, type Plan } from './catalog'
import css from './PlanCard.module.css'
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

export interface PlanFactsProps {
  plan: Plan
  skip?: readonly PlanFactKey[]
  className?: string
}

/** 事实列表（流量、有效期、设备、限速、重置），每条前一个对勾 */
export function PlanFacts({ plan, skip = [], className }: PlanFactsProps) {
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
            限速 <b>{Number((plan.throttle_kbps / 1000).toFixed(3))} Mbps</b>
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

  return <FactList items={items} className={className} />
}

/** 对勾列表（样稿 .facts）：套餐事实与独立节点的要点共用 */
export function FactList({ items, className }: { items: readonly { key: string; content: ReactNode }[]; className?: string }) {
  return (
    <ul className={cx(css.facts, className)}>
      {items.map((item) => (
        <li key={item.key} className={css.factItem}>
          <Icon name="check" size={15} className={css.factIcon} />
          {item.content}
        </li>
      ))}
    </ul>
  )
}

const reducedMotion = () => typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches

/**
 * 大价格（样稿 .price）：「¥」+ 数字 + 单位。数字变了（付款时长分段换档）时旧值上移淡出、新值自下淡入，
 * 单位从旧位置滑到新位置，宽度变化不跳；只动 transform 与 opacity，减少动效时直接换。
 */
export function SwapPrice({ amount, unit }: { amount: string | null; unit: string }) {
  const numRef = useRef<HTMLSpanElement>(null)
  const ghostRef = useRef<HTMLSpanElement>(null)
  const unitRef = useRef<HTMLSpanElement>(null)
  const last = useRef<{ amount: string | null; unitLeft: number } | null>(null)

  useLayoutEffect(() => {
    const num = numRef.current
    const ghost = ghostRef.current
    const per = unitRef.current
    if (!num || !ghost || !per) return
    const prev = last.current
    const unitLeft = per.getBoundingClientRect().left
    last.current = { amount, unitLeft }
    if (!prev || prev.amount === amount || reducedMotion() || typeof num.animate !== 'function') return
    const ease = 'cubic-bezier(0.22, 1, 0.36, 1)'
    // 旧值放进幽灵层：React 不管它的子节点，只在这里写文字
    ghost.textContent = prev.amount ?? '—'
    ghost.animate([{ opacity: 1, transform: 'none' }, { opacity: 0, transform: 'translateY(-10px)' }], { duration: 150, easing: 'ease-in', fill: 'forwards' }).onfinish = () => {
      ghost.textContent = ''
    }
    num.animate([{ opacity: 0, transform: 'translateY(10px)' }, { opacity: 0, transform: 'translateY(10px)', offset: 0.3 }, { opacity: 1, transform: 'none' }], { duration: 420, easing: ease })
    const dx = prev.unitLeft - unitLeft
    if (dx) per.animate([{ transform: `translateX(${dx}px)` }, { transform: 'none' }], { duration: 420, easing: ease })
  }, [amount])

  return (
    <div className={css.price}>
      <span className={css.cur}>¥</span>
      <span className={css.amtBox}>
        <span ref={ghostRef} className={css.ghost} aria-hidden="true" />
        <span ref={numRef} className={css.amt}>
          <Num>{amount ?? '—'}</Num>
        </span>
      </span>
      <span ref={unitRef} className={css.per}>
        {unit}
      </span>
    </div>
  )
}

export interface OfferCardProps {
  /** section 的 id（页面内锚点） */
  id: string
  title: string
  /** 标题旁的角标：soft = 你在用（绿字浅底），solid = 推荐（深绿底白字） */
  badge?: { text: string; tone: 'soft' | 'solid' } | null
  /** 标题上方的眉标（「再买一份」页写站点名）；选购页不写 */
  eyebrow?: string
  description?: ReactNode
  /** 大价格的数字（不带 ¥）；没有价为 null */
  amount: string | null
  /** 价格后的单位：「/ 月」「/ 一次」 */
  unit: string
  /** 价格下的一行小字：其余时长的价、有效期、清零规则 */
  alt?: ReactNode
  facts: ReactNode
  /** 事实列表下的一行小字，如「下期起每期 200G」 */
  factsNote?: ReactNode
  /** 按钮（kit 的 Btn），撑满卡片底部、各卡对齐 */
  action: ReactNode
  /** 按钮下的小字 */
  note?: ReactNode
  /** 正在用的这一款：主题色描边、浅底 */
  current?: boolean
}

/** 选购卡（展示稿 .card）：按时间、一次性、独立节点三种页签同一种版式 */
export function OfferCard({ id, title, badge, eyebrow, description, amount, unit, alt, facts, factsNote, action, note, current = false }: OfferCardProps) {
  return (
    <section className={cx(css.card, current && css.current)} id={id}>
      {eyebrow && <Eyebrow>{eyebrow}</Eyebrow>}
      <div className={css.nm}>
        <h3 className={css.title}>{title}</h3>
        {badge && <span className={cx(css.badge, badge.tone === 'solid' && css.badgeSolid)}>{badge.text}</span>}
      </div>
      <div className={css.desc}>{description}</div>
      <SwapPrice amount={amount} unit={unit} />
      <div className={css.alt}>{alt}</div>
      <div className={css.body}>
        {facts}
        {factsNote && <p className={css.factsNote}>{factsNote}</p>}
      </div>
      <div className={css.act}>{action}</div>
      {note && <p className={css.next}>{note}</p>}
    </section>
  )
}

export interface PlanCardProps {
  plan: Plan
  /** 眉标：站点名；选购页不传 */
  site?: string
  badge?: { text: string; tone: 'soft' | 'solid' } | null
  current?: boolean
  action: ReactNode
  note?: ReactNode
  factsNote?: ReactNode
  /** 卡上显示的价（选购页按付款时长换档）；不给就是主价格，小字列其余时长 */
  pricing?: { amount: number | null; unit: string; alt: ReactNode }
  /** 事实列表里不写的项（已写在价格下小字里的，如一次性的有效期） */
  factsSkip?: readonly PlanFactKey[]
}

/** 主价格与其余各档 */
function defaultPricing(plan: Plan): NonNullable<PlanCardProps['pricing']> {
  const head = headlinePrice(plan)
  if (plan.kind === 'one_time') return { amount: head?.unit_amount ?? null, unit: '/ 一次', alt: null }
  if (!head) return { amount: null, unit: '', alt: null }
  return { amount: head.unit_amount, unit: periodUnit(periodOf(head)), alt: otherPrices(plan, periodOf(head)) }
}

/** 套餐卡：OfferCard 套上套餐的价格与事实（选购页、「再买一份」页） */
export function PlanCard({ plan, site, badge, current, action, note, factsNote, pricing = defaultPricing(plan), factsSkip }: PlanCardProps) {
  return (
    <OfferCard
      id={`plan-${plan.id}`}
      title={plan.name}
      badge={badge}
      eyebrow={site}
      description={plan.description ? <RichText source={plan.description} /> : null}
      amount={pricing.amount === null ? null : moneyShort(pricing.amount).replace(/^¥/, '')}
      unit={pricing.unit}
      alt={pricing.alt}
      facts={<PlanFacts plan={plan} skip={factsSkip} />}
      factsNote={factsNote}
      action={action}
      note={note}
      current={current}
    />
  )
}
