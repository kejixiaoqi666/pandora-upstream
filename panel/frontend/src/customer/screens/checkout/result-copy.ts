import { formatDate } from '../../../core/format'
import { payMethodName, type OrderDetail } from '../common/orders'
import { day, gb, money, type Naming } from '../common/purchase'
import { planTraffic, type Plan } from '../common/catalog'
import type { Subscription } from '../common/subscriptions'
import { pickTrafficQuota } from '../common/traffic'

// ---------------------------------------------------------------------------
// 完成页的文字（原型 order().commit 与 scrResult）：付完（含收银台回跳）后按订单与地址里带回的
// 上下文重建。上下文放在地址里，因为去收银台会离开页面：
//   k=renew|change|new|stack|reset|boost  sub=<那一份>  was=<原到期>  old=<原套餐名>  refund=<退回余额>
//   waived=<免掉的差价>  revive=1（过期后恢复：续费或换套餐）
//   k=node：买（或续）独立节点，sub=<放进的那份>，was=<续费前的到期日>，until=<这次付完用到哪天>
// ---------------------------------------------------------------------------
interface DoneContext {
  kind: 'renew' | 'change' | 'new' | 'stack' | 'reset' | 'node' | 'boost'
  subId: string | null
  was: string | null
  oldPlan: string | null
  refund: number
  waived: number
  revive: boolean
  /** stack / boost 完成页：叠加或加上的流量字节（从地址带回，订单未带时用） */
  stackBytes: number
  /** node：这次付完节点用到哪天（报价行的 period_end） */
  until: string | null
}

export function doneQuery(c: DoneContext): Record<string, string> {
  const q: Record<string, string> = { k: c.kind }
  if (c.subId) q.sub = c.subId
  if (c.was) q.was = c.was
  if (c.oldPlan) q.old = c.oldPlan
  if (c.refund > 0) q.refund = String(c.refund)
  if (c.waived > 0) q.waived = String(c.waived)
  if (c.revive) q.revive = '1'
  if (c.stackBytes > 0) q.stack = String(c.stackBytes)
  if (c.until) q.until = c.until
  return q
}

export function readDone(query: URLSearchParams): DoneContext {
  const k = query.get('k')
  const n = (key: string) => Math.max(0, Number(query.get(key)) || 0)
  return {
    kind: k === 'change' || k === 'new' || k === 'stack' || k === 'reset' || k === 'node' || k === 'boost' ? k : 'renew',
    subId: query.get('sub'),
    was: query.get('was'),
    oldPlan: query.get('old'),
    refund: n('refund'),
    stackBytes: n('stack'),
    waived: n('waived'),
    revive: query.get('revive') === '1',
    until: query.get('until'),
  }
}

/**
 * 「余额付了 ¥29.00，支付宝付了 ¥1.00」/「这次没有花钱」：按各来源实际付了多少写——余额是订单上用掉的余额，
 * 在线那部分是渠道实收（payments 合计，不是订单总额）；渠道按付款方式的叫法说（支付宝、微信支付），不说商户名
 */
export function paidText(o: Pick<OrderDetail, 'balance_applied' | 'payments'>, waived = 0): string {
  const parts: string[] = []
  if (o.balance_applied > 0) parts.push(`余额付了 ${money(o.balance_applied)}`)
  const online = o.payments.reduce((n, p) => n + p.amount, 0)
  // 线下收款是后台人工入账，不说「线下收款付了」，写「线下收款 ¥X」
  const offline = o.payments.length > 0 && o.payments.every((p) => p.method === 'offline')
  if (online > 0) parts.push(offline ? `线下收款 ${money(online)}` : `${payMethodName(o.payments)}付了 ${money(online)}`)
  if (waived > 0) parts.push(`零头 ${money(waived)} 已免`)
  return parts.length ? parts.join('，') : '这次没有花钱'
}

/**
 * 这单落到的那一份：订单详情履约后带 subscription_id（新购是新开的那份，续费、换套餐、叠加是原来那份），
 * 按它认；还没履约（收银台刚回跳）时续费、换套餐、叠加先用地址里带回的那份，新购等它履约。
 */
export function doneSub(order: Pick<OrderDetail, 'subscription_id'>, ctx: Pick<DoneContext, 'kind' | 'subId'>, held: readonly Subscription[]): Subscription | undefined {
  const id = order.subscription_id ?? (ctx.kind === 'new' ? null : ctx.subId)
  return id ? held.find((s) => s.id === id) : undefined
}

const showEnd = (iso: string | null | undefined, timeZone: string | undefined) => {
  if (!iso) return ''
  if (new Date(iso).getUTCFullYear() >= 2090) return '永久'
  return day(iso, undefined, timeZone)
}

interface DoneLines {
  title: string
  happened: string[]
  kept: string[]
  changeable?: string
  /** 换套餐：下一步在 App 里点一次更新 */
  updateHint?: string
  /** 新买：下一步是新链接 + 添加到 App */
  showNewLink: boolean
}

export function doneLines(c: DoneContext, order: OrderDetail, sub: Subscription | undefined, plan: Plan | undefined, held: readonly Subscription[], naming: Naming, balance: number | null, timeZone?: string): DoneLines {
  const paid = paidText(order, c.waived) + (order.balance_applied > 0 && balance !== null ? `；余额还剩 ${money(balance)}` : '')
  const others = held.filter((s) => s.id !== sub?.id)
  const othersFine = others.length ? [`${others.map((x) => `「${naming.sn(x)}」`).join('、')}不受影响`] : []
  const endAt = order.subscription_period_end ?? sub?.current_period_end
  const end = showEnd(endAt, timeZone)
  switch (c.kind) {
    case 'renew':
      return {
        title: c.revive ? '已恢复使用' : '续费好了',
        happened: [`${sub ? naming.who(sub) : '这一份'}用到 ${end}${c.was ? `（原来 ${day(c.was, undefined, timeZone)}${c.revive ? '，已过期' : ''}）` : ''}`, paid],
        kept: ['链接没变，现在用的设备不用重新添加'],
        showNewLink: false,
      }
    case 'change': {
      const np = order.plan_name ?? sub?.plan_name ?? ''
      const once = plan?.kind === 'one_time'
      // 这时 sub 已是换完的那份（plan_name 是新套餐），旧套餐名取地址里带回的 old=；起了名的照用名字
      const was = sub && naming.multi ? (sub.label || (c.oldPlan ? `${c.oldPlan}${naming.tail(sub) ? ` ····${naming.tail(sub)}` : ''}` : '')) : ''
      return {
        title: c.revive ? `已恢复使用，换成${np}` : `已换成${np}`,
        happened: [
          `${was ? `「${was}」` : c.oldPlan ? `你的${c.oldPlan}` : '你的套餐'}已换成${np}${c.was ? `，到期日 ${day(c.was, undefined, timeZone)} → ${end}` : once ? `，${end === '永久' ? '永久有效' : `用到 ${end}`}` : `，用到 ${end}`}`,
          `${plan ? planTraffic(plan) : '流量'}，从 0 开始算${sub?.device_limit != null ? `；最多 ${sub.device_limit} 台同时用` : ''}`,
          c.refund > 0 ? `${money(c.refund)} 已退到余额${balance !== null ? `，现在余额 ${money(balance)}` : ''}（在「钱包」里，可用于续费、买套餐）` : paid,
        ],
        kept: ['链接没变', ...othersFine],
        updateHint: `在 App 里找到「${sub?.client_name ?? '这个配置'}」点一次「更新」，就能看到${np}的节点。`,
        changeable: '想换回来随时可以，在卡片上点「换个套餐」。',
        showNewLink: false,
      }
    }
    case 'new': {
      const endLabel = end === '永久' ? '永久有效' : `用到 ${end}`
      return {
        title: '新的一份买好了',
        happened: [`${sub ? naming.dn(sub) : order.plan_name ?? ''}，${endLabel}`, paid],
        kept: others.length ? [`${others.length === 1 ? `你的${others[0]!.plan_name}` : `原来的 ${others.length} 份`}照常用，链接没变`] : [],
        changeable: others.length && !sub?.label ? '可以在「我的套餐」里给它起个名字，好分清。' : undefined,
        showNewLink: true,
      }
    }
    case 'stack': {
      const bytes = c.stackBytes || plan?.traffic_bytes || 0
      const permanent = sub?.permanent || plan?.prices[0]?.validity_days === null
      const extend = permanent ? '' : end ? `，天数顺延到 ${end}` : ''
      return {
        title: '叠加好了',
        happened: [`已叠加到${sub ? naming.who(sub) : '这一份'}：总流量加上 ${gb(bytes)}${extend}，链接不变`, paid],
        // 顺延后的日期已写在「发生了什么」里，不再列进「没变的」；永久有效的才真没变
        kept: ['链接没变，不用重新添加', ...(permanent ? ['永久有效'] : [])],
        showNewLink: false,
      }
    }
    case 'node': {
      // 订单上的 subscription_period_end 是那份订阅的到期日，不是节点的；节点用到哪天取地址里带回的报价。
      // 节点的日期和选购卡、我的独立节点（common/node-shop.ts）一样写 2027-01-12（docs/style/display.md「时间」）
      const name = order.item_name || '独立节点'
      const until = c.until ? formatDate(c.until, timeZone) : ''
      return {
        title: c.was ? '节点续费好了' : '节点买好了',
        happened: [
          c.was ? `「${name}」用到 ${until}（原来 ${formatDate(c.was, timeZone)}）` : `「${name}」${until ? `用到 ${until}，` : ''}放进了${sub ? naming.who(sub) : '你的订阅'}`,
          paid,
        ],
        kept: ['链接没变，不用重新添加', ...(sub && !c.was ? [`只出现在${naming.who(sub)}的链接里`] : [])],
        updateHint: c.was ? undefined : '在 App 里点一次「更新」，就能看到这个节点。',
        showNewLink: false,
      }
    }
    case 'boost': {
      const bytes = c.stackBytes
      return {
        title: '流量已加上',
        happened: [`${sub ? naming.who(sub) : '这一份'}本期多了 ${gb(bytes)}流量，马上能用`, paid],
        kept: ['链接没变，不用重新添加', '加的流量只在本期有效，本期结束后作废', ...(end ? [`到期日不变（${end}）`] : [])],
        showNewLink: false,
      }
    }
    case 'reset': {
      const limit = sub ? pickTrafficQuota(sub.quotas)?.limit : null
      return {
        title: '本期流量已清零',
        happened: [`${sub ? naming.who(sub) : '这一份'}${limit !== null && limit !== undefined ? `现在能用 ${gb(limit)}` : '已清零'}`, paid],
        kept: ['链接没变，不用重新添加', ...(end ? [`到期日不变（${end}）`] : [])],
        showNewLink: false,
      }
    }
  }
}
