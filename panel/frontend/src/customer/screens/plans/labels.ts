import { href } from '../../../core/router'
import type { Plan } from '../common/catalog'
import { nextUsageText } from '../common/card-text'
import { headlinePrice } from '../common/PlanCard'
import { day, daysLeft, endAfter, type Naming } from '../common/purchase'
import { isLive, type Subscription } from '../common/subscriptions'

// ---------------------------------------------------------------------------
// 选购页套餐卡的按钮与小字（10-16）：落点由确认页 landings 让用户选；这里只拼 ?new= 或 ?plan=
// ---------------------------------------------------------------------------

/** 按钮里最多放几个字的套餐名，再长就只写「购买 / 续费」 */
const CTA_NAME_MAX = 6

export interface PlanCardView {
  tag: { text: string; tone: 'brand' | 'ok' | 'neutral' } | null
  label: string
  /** 按时间卡片上的按钮字（样稿：买标准版 / 续费专业版）；一次性列表照样稿用 label */
  cta: string
  /** 按钮的完整读法（总带套餐名）：cta 因名字太长省掉名字时给 aria-label */
  ctaAria: string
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

export function planCardView(plan: Plan, held: readonly Subscription[], naming: Naming, now: Date = new Date()): PlanCardView {
  const holders = renewOrder(held.filter((s) => s.plan_id === plan.id))
  const owner = holders[0]

  const tag = owner
    ? {
        text: `${naming.multi ? `「${naming.sn(owner)}」在用` : '你在用'}${(() => {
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
        : '买这个'
    : '买这个'

  // 按钮字带上套餐名（样稿：买标准版）；名字长了（如「IEPL-Go-企业专线套餐（不可叠加流量）」）按钮装不下，只留动词，
  // 卡片标题本来就写着名字，读屏用 ctaAria 拿到完整的那句
  const verb = label === '续费' ? '续费' : label === '买这个' ? '买' : null
  const ctaAria = verb ? `${verb}${plan.name}` : label
  const cta = verb ? ([...plan.name].length <= CTA_NAME_MAX ? ctaAria : verb === '买' ? '购买' : verb) : label

  const hrefOut = held.length === 0 ? href('/checkout', { new: plan.id }) : href('/checkout', { plan: plan.id })

  const primary = Boolean(owner) || plan.recommended
  const current = Boolean(owner)

  let note: string | null = null
  if (held.length === 0) {
    const price = headlinePrice(plan)
    if (price) {
      const end = endAfter(now, price)
      if (plan.kind === 'one_time') {
        note = end === null ? '永久有效' : `今天起到 ${day(end, now)}`
      } else {
        note = `今天起到 ${day(end!, now)}`
      }
    }
  } else if (owner) {
    if (label === '续费') note = '下一步选：续在原来那份上，或另开一份'
    else if (label === '再买一份') note = '下一步选：叠加到原来那份，或另开一份'
    else note = '原来那份不能续，会另开一份'
  } else {
    note = '下一步选：另开一份，或换掉现在的一份'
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

  return { tag, label, cta, ctaAria, href: hrefOut, primary, note, current, shown, nextUsage }
}
