import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { formatDate } from '../../../core/format'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { SUBSCRIPTIONS_KEY } from '../../queries'
import { gb, periodOf, periodUnit } from './catalog'
import { moneyShort, periodLabel } from './purchase'

// ---------------------------------------------------------------------------
// 独立节点（选购页、确认页、我的套餐共用）。字段照 Go：
//   GET v1/me/node-shop（order/handler/node_shop.go 的 nodeShopItemResponse）：在售商品与自己的持有情况，不回节点名
//   GET v1/me/node-grants（subscription/handler/node_grants.go 的 myGrantResponse）：我的独立节点
//   POST v1/me/node-grants/:id/bind {subscription_id}：换一份订阅放，回同形的列表；没挂幂等中间件，不带键
// 买的节点（带每月流量，00183）单独计流量：每月按购买日清零、不占订阅的流量，用完只停这个节点。
// 清零时间只用后端给的 reset_at，前端不自己推算（1/31 买的清零日是 3/3，与后端 AddDate 同口径）。
// ---------------------------------------------------------------------------
const shopItemSchema = z.object({
  id: z.string(),
  name: z.string(),
  description: z.string(),
  prices: z.array(z.object({ id: z.string(), interval: z.string(), interval_count: z.number().int(), amount: z.number().int() })),
  /** 此刻持有；held 为真且 held_until 为空是长期有效（后台加的），不用买 */
  held: z.boolean(),
  held_until: z.string().nullable(),
  can_buy: z.boolean(),
  can_renew: z.boolean(),
  /** 持有时节点放在哪一份；没持有或还没放为 null */
  bound_subscription_id: z.string().nullable(),
  /** 新买时能放进的几份（第一份是缺省） */
  bind_targets: z.array(z.string()),
  /** 每月流量（字节）；null = 不限，流量记在放它的那份订阅上 */
  traffic_bytes: z.number().int().nullable(),
})
export type NodeShopItem = z.output<typeof shopItemSchema>
export const nodeShopSchema = z.object({ items: z.array(shopItemSchema) })

const trafficSchema = z.object({ limit_bytes: z.number().int(), used_bytes: z.number().int(), reset_at: z.string() })

const myGrantSchema = z.object({
  id: z.string(),
  node_name: z.string(),
  subscription_id: z.string().nullable(),
  state: z.enum(['active', 'paused', 'ended']),
  source: z.enum(['admin', 'order']),
  expires_at: z.string().nullable(),
  can_rebind: z.boolean(),
  bind_targets: z.array(z.string()),
  /** 本期流量；null = 不限额 */
  traffic: trafficSchema.nullable(),
})
export type MyNodeGrant = z.output<typeof myGrantSchema>
export const myNodeGrantsSchema = z.object({ grants: z.array(myGrantSchema) })

const NODE_SHOP_KEY = ['customer', 'node-shop'] as const
const MY_GRANTS_KEY = ['customer', 'node-grants'] as const
const TOPICS = ['orders.changed', 'subscriptions.changed'] as const

export function useNodeShop() {
  const api = useApi()
  return useQuery({
    queryKey: NODE_SHOP_KEY,
    queryFn: ({ signal }) => api.get('v1/me/node-shop', nodeShopSchema, { signal }),
    select: (d) => d.items,
    meta: { topics: TOPICS },
  })
}

export function useMyNodeGrants() {
  const api = useApi()
  return useQuery({
    queryKey: MY_GRANTS_KEY,
    queryFn: ({ signal }) => api.get('v1/me/node-grants', myNodeGrantsSchema, { signal }),
    select: (d) => d.grants,
    meta: { topics: TOPICS },
  })
}

export function useBindNodeGrant() {
  const api = useApi()
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, subscriptionId }: { id: string; subscriptionId: string }) =>
      api.post(`v1/me/node-grants/${encodeURIComponent(id)}/bind`, myNodeGrantsSchema, { body: { subscription_id: subscriptionId } }),
    onSuccess: (d) => {
      client.setQueryData(MY_GRANTS_KEY, d)
      void client.invalidateQueries({ queryKey: NODE_SHOP_KEY })
      void client.invalidateQueries({ queryKey: SUBSCRIPTIONS_KEY })
    },
  })
}

/** 后端用远未来的到期日表示长期有效时也按长期有效（与完成页 showEnd 同口径） */
const forever = (at: string | null) => at === null || new Date(at).getUTCFullYear() >= 2090

/** 商品的流量一句 */
export function nodeTrafficText(bytes: number | null): string {
  return bytes === null ? '流量记在放它的那份订阅上' : `每月 ${gb(bytes)} 流量，按购买日清零，不占订阅的流量`
}

/** 价签：有 1 个月就标它，没有标最便宜的那档；不止一档时写「起」。单位与套餐卡同一种写法（「/ 月」「/ 季」） */
export function nodePriceTag(item: Pick<NodeShopItem, 'prices'>): { amount: string; per: string } | null {
  const month = item.prices.find((p) => p.interval === 'month' && p.interval_count === 1)
  const pick = month ?? [...item.prices].sort((a, b) => a.amount - b.amount)[0]
  if (!pick) return null
  const unit = periodUnit(periodOf({ billing_interval: pick.interval, interval_count: pick.interval_count })) || `/ ${periodLabel(pick.interval, pick.interval_count)}`
  return { amount: moneyShort(pick.amount), per: `${unit}${item.prices.length > 1 ? ' 起' : ''}` }
}

export interface NodeShopView {
  /** 状态一句：「用到 2026-12-05」「长期有效」「暂停销售」；能买的没持有为 null（不写） */
  status: string | null
  action: { label: string; href: string } | null
  note: string | null
}

/** 商品行的状态与按钮：持有且有到期日 → 续费（关了续费不给）；没持有 → 购买（关了新购不给） */
export function nodeShopView(item: NodeShopItem, timeZone?: string): NodeShopView {
  const to = href('/checkout', { node: item.id })
  if (item.held) {
    if (forever(item.held_until)) return { status: '长期有效', action: null, note: '这个节点已经长期给你用，不用再买' }
    const status = `用到 ${formatDate(item.held_until!, timeZone)}`
    return item.can_renew ? { status, action: { label: '续费', href: to }, note: null } : { status, action: null, note: '这个节点暂时不能续费' }
  }
  if (!item.can_buy) return { status: '暂停销售', action: null, note: null }
  return { status: null, action: { label: '购买', href: to }, note: null }
}

export interface GrantTrafficView {
  /** 剩余比例 0–1（进度条，与订阅卡同口径画剩余） */
  left: number
  low: boolean
  /** 剩多少；用完或用超写「0」 */
  remaining: string
  limit: string
  /** 「2026-03-03 清零」，就是后端的 reset_at */
  reset: string
  exhausted: boolean
}

/** 买的节点这一期的流量；不限额或已到期为 null */
export function grantTrafficView(g: Pick<MyNodeGrant, 'traffic' | 'state'>, timeZone?: string): GrantTrafficView | null {
  const t = g.traffic
  if (!t || g.state === 'ended' || t.limit_bytes <= 0) return null
  const left = Math.min(1, Math.max(0, (t.limit_bytes - t.used_bytes) / t.limit_bytes))
  return {
    left,
    low: left < 0.1,
    remaining: t.used_bytes < t.limit_bytes ? gb(t.limit_bytes - t.used_bytes) : '0',
    limit: gb(t.limit_bytes),
    reset: `${formatDate(t.reset_at, timeZone)} 清零`,
    exhausted: t.used_bytes >= t.limit_bytes,
  }
}

/**
 * 最后一期的流量用完了：清零日不早于到期日（Go 按购买日加一个月算清零日，只买一个月时恒等于到期日），
 * 不续就到期，不会「清零后接着用」，恢复的办法是续费
 */
export function usedUpLastPeriod(g: Pick<MyNodeGrant, 'traffic' | 'expires_at'>): boolean {
  const t = g.traffic
  if (!t || t.used_bytes < t.limit_bytes || forever(g.expires_at)) return false
  return Date.parse(t.reset_at) >= Date.parse(g.expires_at!)
}

/** 状态标签与原因；「在用」只写字、不用状态色（最少样式版只有 warn / danger 两种状态色） */
export function grantStatus(g: MyNodeGrant, timeZone?: string): { label: string; tone: 'warn' | 'neutral'; note: string | null } {
  if (g.state === 'ended') return { label: '已到期', tone: 'neutral', note: null }
  if (g.state === 'active') return { label: '在用', tone: 'neutral', note: null }
  if (g.traffic && g.traffic.used_bytes >= g.traffic.limit_bytes) {
    // 续费不清已用、不挪清零日（Go renewTrafficFields）：续了之后到原到期日新一期开始，行尾的「续费」就是去处
    if (usedUpLastPeriod(g)) {
      return { label: '已暂停', tone: 'warn', note: `这一期的流量用完了，${formatDate(g.expires_at!, timeZone)} 到期；续费后从那天起接着用，订阅不受影响` }
    }
    return { label: '已暂停', tone: 'warn', note: `这一期的流量用完了，${formatDate(g.traffic.reset_at, timeZone)} 清零后接着用，订阅不受影响` }
  }
  if (g.subscription_id === null) return { label: '已暂停', tone: 'warn', note: '还没放进你的订阅，放进去才能用' }
  return {
    label: '已暂停',
    tone: 'warn',
    note: g.can_rebind ? '放它的那份订阅现在用不了，换一份放就能接着用' : '放它的那份订阅现在用不了，续上那份订阅就能接着用',
  }
}

/** 到期一句：长期有效 / 用到 YYYY-MM-DD / YYYY-MM-DD 已到期 */
export function grantExpiry(g: Pick<MyNodeGrant, 'expires_at' | 'state'>, timeZone?: string): string {
  if (forever(g.expires_at)) return '长期有效'
  const d = formatDate(g.expires_at!, timeZone)
  return g.state === 'ended' ? `${d} 已到期` : `用到 ${d}`
}
