import type { StatusTagTone } from '../../../ui'
import type { OrderRow, OrderStatus } from './schemas'

// 订单的叫法（状态、种类、周期、「买了什么」）：订单页与用户详情的订单表共用。12-07 从 users/logic.ts 收回订单模块

/**
 * 库里 5 个状态 → 与用户端同一套叫法（用户端把超时未付归进「已取消」、结果写「超时未支付，已自动取消」，
 * `customer/screens/common/orders.ts` 的 `orderResult`）；后台要分得清，超时那种写「超时取消」
 * （订单页「已取消」筛选同样含 cancelled 与 expired；表格状态列只有 80px、标签不换行，所以不写长的「已取消（超时未支付）」）
 */
export const ORDER_STATUS_VIEW: Record<OrderStatus, { label: string; tone: StatusTagTone }> = {
  pending_payment: { label: '待支付', tone: 'info' },
  paid: { label: '已支付', tone: 'ok' },
  fulfilled: { label: '已支付', tone: 'ok' },
  cancelled: { label: '已取消', tone: 'neutral' },
  expired: { label: '超时取消', tone: 'neutral' },
}

// 侧栏「订单」徽标与仪表盘「超时未支付订单」数的是下单超过 STALE_ORDER_SECONDS 还没付的单（Go StaleOrderAfter），
// 订单页的「超时未支付」筛选与橙色标签用同一个阈值，三处数目对得上
export const STALE_ORDER_SECONDS = 1800

/** 订单页用的状态：刚下的待支付单是在等用户（蓝），过了阈值还没付的才要人看（橙） */
export function orderStatusView(o: Pick<OrderRow, 'status' | 'created_at'>, now: Date): { label: string; tone: StatusTagTone } {
  if (o.status === 'pending_payment' && now.getTime() - Date.parse(o.created_at) > STALE_ORDER_SECONDS * 1000) return { label: '超时未支付', tone: 'warn' }
  return ORDER_STATUS_VIEW[o.status]
}

const INTERVAL_LABELS: Record<string, string> = {
  day: '日付',
  week: '周付',
  month: '月付',
  quarter: '季付',
  year: '年付',
  one_time: '一次性',
}

// 订单种类的封闭枚举归订单与收款模块；这里按字符串查，种类增删时没写到的退回空串
const KIND_LABELS: Readonly<Record<string, string>> = {
  new: '新购',
  renewal: '续费',
  upgrade: '变更套餐',
  stack: '叠加',
  topup: '余额充值',
  traffic_reset: '流量重置',
  node: '节点购买',
  boost: '流量加油包',
}

/** 续费、变更、叠加、加油包单在「买了什么」前标出类型，不然和新购长得一样 */
const KIND_PREFIXED: ReadonlySet<string> = new Set(['renewal', 'upgrade', 'stack', 'node', 'boost'])

/** 订单种类的中文名（后台订单列表的「类型」列）；没写到的种类退回空串 */
export function orderKindLabel(kind: string): string {
  return KIND_LABELS[kind] ?? ''
}

/** 订单周期：月付、季付、半年付、年付、一次性；其余按月数写「N 个月」（用户 11-07：6 × 月付应写半年付）；没有周期（充值单）为空串 */
export function orderCycle(o: Pick<OrderRow, 'interval' | 'interval_count'>): string {
  const every = INTERVAL_LABELS[o.interval]
  if (!every) return ''
  const n = o.interval_count
  if (n <= 1) return every
  if (o.interval === 'month') {
    if (n === 3) return '季付'
    if (n === 6) return '半年付'
    if (n === 12) return '年付'
    return `${n} 个月`
  }
  if (o.interval === 'year') return `${n} 年`
  return `${n} × ${every}`
}

/** 订单「买了什么」：[类型 ·] 套餐名 · 周期（多项时提示还有几项）；充值单没有套餐名 */
export function orderWhat(o: Pick<OrderRow, 'plan_name' | 'interval' | 'interval_count' | 'item_count'> & { kind: string }): string {
  const tag = o.plan_name && KIND_PREFIXED.has(o.kind) ? KIND_LABELS[o.kind] : ''
  const name = o.plan_name || KIND_LABELS[o.kind] || ''
  const cycle = orderCycle(o)
  const more = o.item_count > 1 ? ` 等 ${o.item_count} 项` : ''
  return [tag, name, cycle].filter(Boolean).join(' · ') + more
}
