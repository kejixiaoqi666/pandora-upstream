import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { SUBSCRIPTIONS_KEY } from '../../queries'
import { gb } from './catalog'

// ---------------------------------------------------------------------------
// GET v1/me/node-shop：独立节点商品列表（V-84 二期）。买了加进自己的订阅线路，不能赠送。
// 字段与 Go node/handler 的 shopResponse 一一对应；不回节点名与地址，只有商品名、说明、在售价格档与自己的持有情况。
// ---------------------------------------------------------------------------
const shopPriceSchema = z.object({
  id: z.string(),
  interval: z.string(),
  interval_count: z.number().int(),
  amount: z.number().int(),
})

const shopItemSchema = z.object({
  id: z.string(),
  name: z.string(),
  description: z.string(),
  prices: z.array(shopPriceSchema),
  /** 此刻持有；held_until 为空且 held 为真是长期有效（后台赠的），不用买 */
  held: z.boolean(),
  held_until: z.string().nullable(),
  can_buy: z.boolean(),
  can_renew: z.boolean(),
  /** 持有时节点放在哪一份；没持有或还没放进任何一份为 null */
  bound_subscription_id: z.string().nullable(),
  /** 新买时能放进的几份（到期晚的在前，第一份是缺省） */
  bind_targets: z.array(z.string()),
  /** 每月流量（字节），按购买日每月清零、不扣套餐；null = 不限 */
  traffic_bytes: z.number().int().nullable(),
})
export type NodeShopItem = z.output<typeof shopItemSchema>
export const nodeShopSchema = z.object({ items: z.array(shopItemSchema) })

const NODE_SHOP_KEY = ['portal', 'node-shop'] as const

export function useNodeShop() {
  const api = useApi()
  return useQuery({
    queryKey: NODE_SHOP_KEY,
    queryFn: ({ signal }) => api.get('v1/me/node-shop', nodeShopSchema, { signal }),
    select: (d) => d.items,
    meta: { topics: ['orders.changed', 'subscriptions.changed'] },
  })
}

// ---------------------------------------------------------------------------
// GET v1/me/node-grants：我的独立节点（Go node/handler/my_grants.go 的 myGrantResponse）。
// 一个节点只放在自己的一份套餐里，线路与流量都跟那一份走；那一份不能用了节点暂停，等用户换一份放。
// POST v1/me/node-grants/:id/bind {subscription_id}：换一份放，回同形的列表；没挂幂等中间件，不带键。
// ---------------------------------------------------------------------------
const myGrantSchema = z.object({
  id: z.string(),
  node_name: z.string(),
  subscription_id: z.string().nullable(),
  state: z.enum(['active', 'paused', 'ended']),
  source: z.enum(['admin', 'order']),
  expires_at: z.string().nullable(),
  can_rebind: z.boolean(),
  bind_targets: z.array(z.string()),
  /** 这个节点自己的本月流量（00183）；null = 不限，跟着放它的那份套餐走 */
  traffic: z
    .object({
      limit_bytes: z.number().int(),
      used_bytes: z.number().int(),
      reset_at: z.string(),
    })
    .nullable(),
})
export type MyNodeGrant = z.output<typeof myGrantSchema>
export const myNodeGrantsSchema = z.object({ grants: z.array(myGrantSchema) })

const MY_GRANTS_KEY = ['portal', 'node-grants'] as const

export function useMyNodeGrants() {
  const api = useApi()
  return useQuery({
    queryKey: MY_GRANTS_KEY,
    queryFn: ({ signal }) => api.get('v1/me/node-grants', myNodeGrantsSchema, { signal }),
    select: (d) => d.grants,
    meta: { topics: ['orders.changed', 'subscriptions.changed'] },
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
      // 线路名单跟着换了：这一份的节点列表要重拉
      void client.invalidateQueries({ queryKey: SUBSCRIPTIONS_KEY })
    },
  })
}

/** 「我的独立节点」一行的状态：在用 / 暂停（附原因） / 已到期 */
export function myGrantStatus(g: MyNodeGrant): { label: string; tone: 'ok' | 'warn' | 'neutral'; note: string | null } {
  if (g.state === 'ended') return { label: '已到期', tone: 'neutral', note: null }
  if (g.state === 'paused') {
    if (g.traffic && g.traffic.used_bytes >= g.traffic.limit_bytes) {
      return { label: '暂停', tone: 'warn', note: `这个节点本月的流量用完了，${ymd(new Date(g.traffic.reset_at))} 清零后接着用` }
    }
    return {
      label: '暂停',
      tone: 'warn',
      note:
        g.subscription_id === null
          ? '还没放进任何一份套餐，放进去才能用'
          : g.can_rebind
            ? '放它的那份套餐现在用不了（到期或流量用完），换一份放就能接着用'
            : '放它的那份套餐现在用不了（到期或流量用完），把那一份续上或重置流量就能接着用',
    }
  }
  return { label: '在用', tone: 'ok', note: null }
}

/** 到期一行：长期有效 / 用到 YYYY-MM-DD / YYYY-MM-DD 到期 */
export function myGrantExpiry(g: MyNodeGrant): string {
  if (g.expires_at === null || new Date(g.expires_at).getUTCFullYear() >= END_YEAR_SENTINEL) return '长期有效'
  const text = ymd(new Date(g.expires_at))
  return g.state === 'ended' ? `${text} 已到期` : `用到 ${text}`
}

/** 节点自己的流量一行：「本月已用 12G / 共 100G，12-05 清零」；不限额的不写 */
export function myGrantTraffic(g: MyNodeGrant): string | null {
  if (!g.traffic || g.state === 'ended') return null
  return `本月已用 ${gb(g.traffic.used_bytes)} / 共 ${gb(g.traffic.limit_bytes)}，${ymd(new Date(g.traffic.reset_at))} 清零`
}

/** 商品卡上的流量说明：「每月 100G，按购买日清零，不占套餐流量」；不限的写「不限流量，用的是放它那份套餐的流量」 */
export function nodeShopTraffic(item: Pick<NodeShopItem, 'traffic_bytes'>): string {
  return item.traffic_bytes === null ? '流量算在放它的那份套餐里' : `每月 ${gb(item.traffic_bytes)}，按购买日清零，不占套餐流量`
}

function ymd(day: Date): string {
  return `${day.getFullYear()}-${String(day.getMonth() + 1).padStart(2, '0')}-${String(day.getDate()).padStart(2, '0')}`
}

export interface NodeShopView {
  /** 状态一行：「还没买」「用到 2026-12-05」「长期有效」 */
  status: string
  /** 主按钮：买 / 续费 / null（长期有效或暂停销售时不给） */
  action: { label: string } | null
  /** 没按钮时的原因，写在旁边 */
  note: string | null
}

const END_YEAR_SENTINEL = 2090

/** 商品卡的状态与按钮：持有且有到期日 → 续费（关了续费就不给）；没持有 → 买（关了新购就不给） */
export function nodeShopView(item: NodeShopItem, hasLiveSub: boolean): NodeShopView {
  if (item.held) {
    if (item.held_until === null || new Date(item.held_until).getUTCFullYear() >= END_YEAR_SENTINEL) {
      return { status: '长期有效', action: null, note: '这个节点已经长期属于你，不用再买' }
    }
    const text = ymd(new Date(item.held_until))
    return item.can_renew
      ? { status: `用到 ${text}`, action: { label: '续费' }, note: hasLiveSub ? null : '需要先有一份生效的套餐，节点才会出现在你的套餐里' }
      : { status: `用到 ${text}`, action: null, note: '暂时不能续费' }
  }
  if (!item.can_buy) return { status: '暂不销售', action: null, note: null }
  return { status: '还没买', action: { label: '购买' }, note: hasLiveSub ? null : '需要先有一份生效的套餐' }
}
