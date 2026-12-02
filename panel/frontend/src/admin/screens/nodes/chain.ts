import { z } from 'zod'

// 入口链式组（GET v1/chain-groups，node/handler/chain.go 的 DTO）：一个入口节点一个组，成员是落地节点。
// 成员编号 code 在组内只增不回收；link_node_id / link_port 是入口到落地的内部链路，开通前为 null。

export const CHAIN_LINK_PROTOCOLS = ['ss2022', 'reality'] as const
export type ChainLinkProtocol = (typeof CHAIN_LINK_PROTOCOLS)[number]

/** 链路协议的中文名；reality 后端已留位，v1 只开通 ss2022 */
export const CHAIN_LINK_LABEL: Record<ChainLinkProtocol, string> = { ss2022: 'SS2022', reality: 'VLESS Reality' }

export const chainMemberSchema = z.object({
  id: z.string(),
  code: z.number(),
  landing_node_id: z.string(),
  link_node_id: z.string().nullable(),
  link_port: z.number().nullable(),
  name: z.string().nullable(),
  traffic_rate_factor: z.number(),
  enabled: z.boolean(),
  sort_order: z.number(),
  /** 这个落地选的路由组（00181）；null = 不开路由，全走落地 */
  route_group_id: z.string().nullable(),
  /** 这个落地关掉的所选路由组规则键（00182，键见 group routing 的 routes[].key）；空 = 全开 */
  route_rules_off: z.array(z.string()),
  row_version: z.number(),
})
export type ChainMember = z.output<typeof chainMemberSchema>

/** 解锁出口状态：ok 正常、down 故障、pending 等待首次探测、unprobed 不探测（非 shadowsocks） */
export const routeExitSchema = z.object({
  tag: z.string(),
  state: z.enum(['ok', 'down', 'pending', 'unprobed']),
  since: z.string().nullable(),
  error: z.string(),
})
export type RouteExit = z.output<typeof routeExitSchema>

export const ROUTE_EXIT_LABEL: Record<RouteExit['state'], string> = { ok: '正常', down: '故障', pending: '探测中', unprobed: '不探测' }

export const chainGroupSchema = z.object({
  id: z.string(),
  name: z.string(),
  entry_node_id: z.string(),
  link_protocol: z.enum(CHAIN_LINK_PROTOCOLS),
  enabled: z.boolean(),
  /** 路由总开关：打开后各落地按自己选的路由组走解锁出口，没选的落地照旧全走落地 */
  route_enabled: z.boolean(),
  /** 开关开着但没生效的原因（如入口节点端不支持规则集）；空 = 正常 */
  route_note: z.string(),
  /** 各落地所选路由组的出口探测状态（同名出口合成一行，取最坏）（开关开着才有）：故障的出口规则暂停注入，命中流量走落地，恢复后自动注回 */
  route_exits: z.array(routeExitSchema),
  row_version: z.number(),
  members: z.array(chainMemberSchema),
  created_at: z.string(),
  updated_at: z.string(),
})
export type ChainGroup = z.output<typeof chainGroupSchema>

export const chainGroupsResponse = z.object({ groups: z.array(chainGroupSchema) })

/** 一个成员在订阅里的线路名：成员名，空则用落地节点名 */
export function memberLabel(m: ChainMember, landingName: string | undefined): string {
  return m.name?.trim() || landingName || '（落地节点已删除）'
}

/**
 * 编辑框里一个落地的路由组选择、关掉的规则与原值的差异，组成成员 PATCH 字段；没变返回空对象（'' = 不选）。
 * 换路由组时后端会清空关掉的规则，所以只在新组里有关掉的才带上；不选路由组时不带。
 */
export function memberRoutePatch(m: Pick<ChainMember, 'route_group_id' | 'route_rules_off'>, groupId: string, off: readonly string[] = []): { route_group_id?: string | null; route_rules_off?: string[] } {
  const next = groupId || null
  const keys = next ? [...new Set(off)].sort() : []
  if (next !== m.route_group_id) return keys.length > 0 ? { route_group_id: next, route_rules_off: keys } : { route_group_id: next }
  if (!next || keys.join(',') === [...m.route_rules_off].sort().join(',')) return {}
  return { route_rules_off: keys }
}

/** 组卡片上的路由摘要：启用落地按所选路由组计数（按首次出现的顺序），没选的另计；名字取不到写「（已删除）」 */
export function routeSummary(members: readonly ChainMember[], groupName: (id: string) => string | undefined): string {
  const counts = new Map<string, number>()
  let none = 0
  for (const m of members) {
    if (!m.enabled) continue
    if (m.route_group_id) counts.set(m.route_group_id, (counts.get(m.route_group_id) ?? 0) + 1)
    else none++
  }
  const parts = [...counts].map(([id, n]) => `${groupName(id) ?? '（已删除）'} ${n}`)
  if (none > 0) parts.push(`未选 ${none}（全走落地）`)
  return parts.join(' · ')
}

/** 倍率输入：正数，最多两位小数；返回 null 表示不合法 */
export function parseFactor(raw: string): number | null {
  const t = raw.trim()
  if (!/^\d+(\.\d{1,2})?$/.test(t)) return null
  const n = Number(t)
  return n > 0 ? n : null
}

/** 拖动排序：把 id 序列里的 from 项挪到 to 项的位置（其余顺延），任一越界或相同原样返回 */
export function moveTo(ids: readonly string[], from: number, to: number): string[] {
  if (from === to || from < 0 || to < 0 || from >= ids.length || to >= ids.length) return [...ids]
  const out = [...ids]
  const [item] = out.splice(from, 1)
  out.splice(to, 0, item!)
  return out
}

/** 按 order 里的顺序排成员；order 里没有的成员保持原相对顺序排在后面 */
export function orderMembers(members: readonly ChainMember[], order: readonly string[] | null): ChainMember[] {
  if (!order) return [...members]
  const rank = new Map(order.map((id, i) => [id, i]))
  return [...members].sort((a, b) => (rank.get(a.id) ?? order.length) - (rank.get(b.id) ?? order.length))
}

/** 把成员 id 序列里第 i 项与相邻项互换，越界原样返回 */
export function moveMember(ids: readonly string[], i: number, delta: -1 | 1): string[] {
  const j = i + delta
  if (j < 0 || j >= ids.length) return [...ids]
  const out = [...ids]
  ;[out[i], out[j]] = [out[j]!, out[i]!]
  return out
}
