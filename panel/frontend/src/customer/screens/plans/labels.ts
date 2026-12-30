import { href } from '../../../core/router'
import { headlinePrice, periodMonths, periodOf, periodUnit, priceFor, type PeriodKey, type Plan, type Price } from '../common/catalog'
import { nextUsageText } from '../common/card-text'
import { day, daysLeft, endAfter, moneyShort, type Naming } from '../common/purchase'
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

/**
 * 独立节点页签的两组（12-05）：「我的」= 商店里持有的 + 后台直接给的（不在商店里，没到期的）；「其余」= 没持有的，
 * 能买的在前、暂停销售的沉底。搜索词按名字与说明包含匹配（不分大小写），两组一起筛。
 */
export function nodeSections<I extends { name: string; description: string; held: boolean; can_buy: boolean }, G extends { node_name: string }>(
  items: readonly I[],
  gifted: readonly G[],
  query: string,
): { mine: I[]; gifted: G[]; rest: I[] } {
  const q = query.trim().toLowerCase()
  const hit = (...texts: string[]) => q === '' || texts.some((t) => t.toLowerCase().includes(q))
  const shown = items.filter((i) => hit(i.name, i.description))
  return {
    mine: shown.filter((i) => i.held),
    gifted: gifted.filter((g) => hit(g.node_name)),
    rest: shown.filter((i) => !i.held).sort((a, b) => Number(b.can_buy) - Number(a.can_buy)),
  }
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
  /** 站点时区（useSiteTimeZone()），「今天起到…」按它写 */
  timeZone?: string,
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
        note = end === null ? '永久有效' : `今天起到 ${day(end, now, timeZone)}`
      } else {
        note = `今天起到 ${day(end!, now, timeZone)}`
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
// 按时间页签的付款时长分段（12-04 展示稿，12-05 改成真正的筛选）：选项取在列按时间套餐价格时长的并集，
// 缺省月付、没有就最短的那档；只列有所选时长的套餐，卡上只写这一档的价（别的档切分段就看得到，不在卡上重复），
// 长于一个月的档在价格下写折合每月多少（12-24 营收方案「长有效期摆上首屏」）。
// 界面里不说「周期」（叫法守卫）。
// ---------------------------------------------------------------------------

/** 在列按时间套餐的价格时长并集，按时长从短到长 */
export function periodChoices(plans: readonly Pick<Plan, 'kind' | 'prices'>[]): PeriodKey[] {
  const keys = new Set<PeriodKey>()
  for (const p of plans) if (p.kind === 'subscription') for (const pr of p.prices) keys.add(periodOf(pr))
  return [...keys].sort((a, b) => (periodMonths(a) ?? 999) - (periodMonths(b) ?? 999))
}

/** 缺省选月付；没有月付选最短的那档；一档都没有为 null */
export const defaultPeriod = (choices: readonly PeriodKey[]): PeriodKey | null => (choices.includes('1m') ? '1m' : (choices[0] ?? null))

/** 一次性页签上的起价：在列一次性套餐里最便宜的那个价；没有为 null */
export function onceFrom(plans: readonly Pick<Plan, 'kind' | 'prices'>[]): number | null {
  const all = plans.filter((p) => p.kind === 'one_time').flatMap((p) => p.prices.map((pr) => pr.unit_amount))
  return all.length ? Math.min(...all) : null
}

/** 按所选时长筛选：没有这一档价的套餐不列；period 为 null（没有可选时长）时不筛 */
export const withPeriod = (plans: readonly Plan[], period: PeriodKey | null): Plan[] => (period === null ? [...plans] : plans.filter((p) => priceFor(p, period) !== undefined))

export interface CardPrice {
  /** 卡上的大价格；套餐一个价都没有为 null */
  price: Price | null
  /** 价格后的单位：「/ 月」「/ 季」；一次性是「/ 一次」 */
  unit: string
  /** 价格下的小字：长于一个月的档「折合 ¥49.17 / 月」；别的为 null */
  perMonth: string | null
  /** 价格旁的「省 ¥109」：比按月付满同样时长少付的钱；没有月付价、没省、或两种买法给的流量不一样时为 null */
  save: string | null
}

/** 按所选时长取卡上的价；period 为 null（没有可选时长）或套餐没有这一档时用主价格 */
export function cardPrice(plan: Plan, period: PeriodKey | null): CardPrice {
  if (plan.kind === 'one_time') return { price: headlinePrice(plan), unit: '/ 一次', perMonth: null, save: null }
  const price = (period ? priceFor(plan, period) : undefined) ?? headlinePrice(plan)
  if (!price) return { price: null, unit: '', perMonth: null, save: null }
  const months = periodMonths(periodOf(price))
  const perMonth = months !== null && months > 1 ? `折合 ${moneyShort(Math.round(price.unit_amount / months))} / 月` : null
  return { price, unit: periodUnit(periodOf(price)), perMonth, save: saveText(plan, price, months) }
}

/**
 * 只在流量也一样时才说省：按月重置或不限流量的，年付与月付 12 次用到的流量相同；
 * 随付款时长重置的（traffic_reset = cycle），年付整年只给一份流量，月付给 12 份，比价钱会误导。
 */
function saveText(plan: Plan, price: Price, months: number | null): string | null {
  const monthly = priceFor(plan, '1m')
  if (!monthly || months === null || (plan.traffic_reset !== 'month' && plan.traffic_bytes !== null)) return null
  const saved = monthly.unit_amount * months - price.unit_amount
  return saved > 0 ? `省 ${moneyShort(saved)}` : null
}

/** 卡片标题旁的角标：在用（绿字浅底）、推荐（深绿底） */
export const cardBadge = (tag: PlanCardView['tag']): { text: string; tone: 'soft' | 'solid' } | null =>
  tag ? { text: tag.text, tone: tag.tone === 'brand' ? 'solid' : 'soft' } : null
