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
  row_version: z.number(),
})
export type ChainMember = z.output<typeof chainMemberSchema>

export const chainGroupSchema = z.object({
  id: z.string(),
  name: z.string(),
  entry_node_id: z.string(),
  link_protocol: z.enum(CHAIN_LINK_PROTOCOLS),
  enabled: z.boolean(),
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
