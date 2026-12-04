import { href } from '../../../core/router'
import { headlinePrice, periodMonths, periodOf, periodUnit, priceFor, sortPrices, type PeriodKey, type Plan, type Price } from '../common/catalog'
import { nextUsageText } from '../common/card-text'
import { otherPrices, periodName } from '../common/PlanCard'
import { day, daysLeft, endAfter, type Naming } from '../common/purchase'
import { isLive, type Subscription } from '../common/subscriptions'

// ---------------------------------------------------------------------------
// 选购页套餐卡的按钮与小字（10-16）：没有份时拼 ?new=，「续费」直接拼 ?renew=<那份>&from=plans（12-04），
// 其余由确认页 landings 让用户选落点，拼 ?plan=
// ---------------------------------------------------------------------------

export interface PlanCardView {
  tag: { text: string; tone: 'brand' | 'ok' | 'neutral' } | null
  label: string
  /** 按时间卡片上的按钮字（样稿：买标准版 / 续费专业版）；一次性列表照样稿用 label */
  cta: string
  href: string
  primary: boolean
  note: string | null
  /** 正在用的这一款：卡片换底色 */
  current: boolean
  /** 卡上事实（流量、设备、限速）按哪份套餐字段显示：持有按时间款时用 owner.usage 盖住目录用量 */
  shown: Plan
  /** 下期用量与现在不同时的一行小字；没有 owner 或没有变化时为 null */
  nextUsage: string | null
}

const endOf = (s: Subscription) => (s.current_period_end ? new Date(s.current_period_end).getTime() : Number.MAX_SAFE_INTEGER)

/** 同款可续的次序（与服务端 purchase.Options 的 renew 次序一致）：生效中按到期从早到晚，再接过期的按到期从晚到早 */
export function renewOrder(holders: readonly Subscription[]): Subscription[] {
  const live = holders.filter(isLive).sort((a, b) => endOf(a) - endOf(b))
  const expired = holders.filter((s) => !isLive(s)).sort((a, b) => endOf(b) - endOf(a))
  return [...live, ...expired]
}

/**
 * price 是卡上显示的那一档（按时间卡随付款时长分段换，缺省是主价格）：按钮带 &price= 让确认页预选这一档，
 * 还没有份时「今天起到…」也按它算。一次性只有一档，不带 &price=。
 */
export function planCardView(
  plan: Plan,
  held: readonly Subscription[],
  naming: Naming,
  now: Date = new Date(),
  price: Price | null = headlinePrice(plan),
): PlanCardView {
  const holders = renewOrder(held.filter((s) => s.plan_id === plan.id))
  const owner = holders[0]

  const tag = owner
    ? {
        text: `${naming.multi ? (owner.label ? `「${owner.label}」在用` : `在用 ····${naming.tail(owner)}`) : '你在用'}${(() => {
          const left = daysLeft(owner.current_period_end, now)
          return left !== null && left <= 0 ? ' · 已过期' : ''
        })()}`,
        tone: 'ok' as const,
      }
    : plan.recommended
      ? { text: '推荐', tone: 'brand' as const }
      : null

  const label = owner
    ? owner.plan_kind === 'subscription' && owner.renewable
      ? '续费'
      : owner.plan_kind === 'one_time' && owner.stackable
        ? '再买一份'
        : '购买'
    : '购买'

  // 按钮字写动作，不带套餐名（名字已在卡片标题上，长名字会撑破按钮）
  const cta = label

  const priceQuery = plan.kind === 'subscription' && price ? { price: price.id } : {}
  // 「续费」与我的套餐主卡的续费一样直接去续费确认页（用户 12-04 定），不先问放到哪里；
  // from=plans 让确认页给「要给别人另买一份…？」的出路。其余有份时由确认页的落点让用户选
  const hrefOut =
    held.length === 0
      ? href('/checkout', { new: plan.id, ...priceQuery })
      : owner && label === '续费'
        ? href('/checkout', { renew: owner.id, from: 'plans', ...priceQuery })
        : href('/checkout', { plan: plan.id, ...priceQuery })

  const primary = Boolean(owner) || plan.recommended
  const current = Boolean(owner)

  let note: string | null = null
  if (held.length === 0) {
    if (price) {
      const end = endAfter(now, price)
      if (plan.kind === 'one_time') {
        note = end === null ? '永久有效' : `今天起到 ${day(end, now)}`
      } else {
        note = `今天起到 ${day(end!, now)}`
      }
    }
  } else if (owner && label === '购买') {
    // 原来那份不能续：确认页只剩「另开一份」一个选项会被自动跳过，所以在这里先说一声。
    // 别的情况（续、叠加、另开、换掉）确认页的 LandingChooser 会让用户自己选，这里不重复
    note = '原来那份不能续，会另开一份'
  }

  const shown: Plan =
    owner && owner.plan_kind === 'subscription'
      ? {
          ...plan,
          traffic_bytes: owner.usage.traffic_bytes,
          max_devices: owner.usage.device_limit,
          throttle_kbps: owner.usage.throttle_kbps,
        }
      : plan
  const nextUsage = owner ? nextUsageText(owner) : null

  return { tag, label, cta, href: hrefOut, primary, note, current, shown, nextUsage }
}

// ---------------------------------------------------------------------------
// 按时间页签的付款时长分段（12-04 展示稿）：选项取在列按时间套餐价格时长的并集，缺省月付、没有就最短的那档；
// 每张卡的大价格换成所选时长的价，价格下的小字列其余时长。某个套餐没有所选时长时照常显示它的主价格，
// 并写明只有哪几档可选。界面里不说「周期」（叫法守卫）。
// ---------------------------------------------------------------------------

/** 在列按时间套餐的价格时长并集，按时长从短到长 */
export function periodChoices(plans: readonly Pick<Plan, 'kind' | 'prices'>[]): PeriodKey[] {
  const keys = new Set<PeriodKey>()
  for (const p of plans) if (p.kind === 'subscription') for (const pr of p.prices) keys.add(periodOf(pr))
  return [...keys].sort((a, b) => (periodMonths(a) ?? 999) - (periodMonths(b) ?? 999))
}

/** 缺省选月付；没有月付选最短的那档；一档都没有为 null */
export const defaultPeriod = (choices: readonly PeriodKey[]): PeriodKey | null => (choices.includes('1m') ? '1m' : (choices[0] ?? null))

export interface CardPrice {
  /** 卡上的大价格；套餐一个价都没有为 null */
  price: Price | null
  /** 价格后的单位：「/ 月」「/ 季」；一次性是「/ 一次」 */
  unit: string
  /** 价格下的小字：其余时长的价（「月付 ¥45 · 季付 ¥128」），缺所选时长时先写「只有季付、年付可选」；没有可写的为 null */
  alt: string | null
}

/** 按所选时长取卡上的价；period 为 null（没有可选时长）时用主价格 */
export function cardPrice(plan: Plan, period: PeriodKey | null): CardPrice {
  if (plan.kind === 'one_time') return { price: headlinePrice(plan), unit: '/ 一次', alt: null }
  const chosen = period ? priceFor(plan, period) : undefined
  const price = chosen ?? headlinePrice(plan)
  if (!price) return { price: null, unit: '', alt: null }
  const shownKey = periodOf(price)
  const only = period && !chosen ? `只有${[...new Set(sortPrices(plan.prices).map((p) => periodName(periodOf(p))))].join('、')}可选` : null
  const alt = [only, otherPrices(plan, shownKey)].filter(Boolean).join(' · ')
  return { price, unit: periodUnit(shownKey), alt: alt || null }
}

/** 卡片标题旁的角标：在用（绿字浅底）、推荐（深绿底） */
export const cardBadge = (tag: PlanCardView['tag']): { text: string; tone: 'soft' | 'solid' } | null =>
  tag ? { text: tag.text, tone: tag.tone === 'brand' ? 'solid' : 'soft' } : null
