import { useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { formatBytes, formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'

// ---------------------------------------------------------------------------
// 独立节点：把某个节点单独授权给某个用户（后端 node 模块的 grantResponse）。
// 授权的节点只出现在他的订阅里、只放行他。买的（带每月流量，00183）单独计流量、按购买日清零、用完只停这个节点；
// 后台加的不限流量，流量记在放它的那一份上。
// ---------------------------------------------------------------------------
export const grantSchema = z.object({
  id: z.string(),
  node_id: z.string(),
  node_name: z.string(),
  user_id: z.string(),
  user_email: z.string(),
  // 节点放在这个用户的哪一份；null = 还没放（不服务，等用户或管理员放进一份）
  subscription_id: z.string().nullable(),
  source: z.enum(['admin', 'order']),
  status: z.enum(['active', 'revoked', 'expired']),
  effective: z.boolean(),
  expires_at: z.string().nullable(),
  note: z.string(),
  created_at: z.string(),
  revoked_at: z.string().nullable(),
  /** 这个节点自己的本期流量（00183）；null = 不限，流量记在放它的那一份上 */
  traffic: z.object({ limit_bytes: z.number(), used_bytes: z.number(), reset_at: z.string() }).nullable(),
})
export type Grant = z.output<typeof grantSchema>
export const grantListSchema = z.object({ grants: z.array(grantSchema) })
export const grantRevokedSchema = z.object({ deleted: z.boolean() })

export const GRANT_NOTE_MAX = 200

const GK = ['admin', 'node-grants'] as const

export function useUserGrants(userId: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'user', userId],
    queryFn: ({ signal }) => api.get(`v1/users/${encodeURIComponent(userId)}/node-grants`, grantListSchema, { signal }),
  })
}

/** 节点页「单独授权的用户」：GET v1/nodes/:id/grants（这个节点上的全部授权，含已收回、已到期） */
export function useNodeGrants(nodeId: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'node', nodeId],
    queryFn: ({ signal }) => api.get(`v1/nodes/${encodeURIComponent(nodeId)}/grants`, grantListSchema, { signal }),
  })
}

/** 写成功后：两处列表一起重拉（用户页与节点页看的是同一批授权） */
export function useInvalidateGrants() {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: GK })
}

export type GrantState = { label: string; tone: 'ok' | 'warn' | 'neutral' }

/** 一条授权此刻的状态：有效（含快到期）/ 已到期 / 已收回 */
export function grantState(g: Pick<Grant, 'status' | 'effective' | 'expires_at'>, now: Date): GrantState {
  if (g.status === 'revoked') return { label: '已收回', tone: 'neutral' }
  if (g.status === 'expired' || !g.effective) return { label: '已到期', tone: 'neutral' }
  if (g.expires_at && new Date(g.expires_at).getTime() - now.getTime() < 3 * 86_400_000) return { label: '即将到期', tone: 'warn' }
  return { label: '有效', tone: 'neutral' }
}

/** 授权的流量两行（表里节点格窄，分开写，清零只写到日，完整时间在悬停提示里）：「12.0 GB / 100 GB」（表头已写「流量」）与「2027-03-03 清零」，
 *  用完第二行写「已用完，… 清零前暂停」；不限只有一行「流量记在套餐上」 */
export function grantTrafficLines(t: Grant['traffic']): string[] {
  if (t === null) return ['流量记在套餐上']
  const at = formatDateTime(t.reset_at).slice(0, 10)
  return [`${formatBytes(t.used_bytes)} / ${formatBytes(t.limit_bytes)}`, t.used_bytes >= t.limit_bytes ? `已用完，${at} 清零前暂停` : `${at} 清零`]
}

/** 有效授权排前面，其余按创建时间新的在前 */
export function sortGrants(list: readonly Grant[]): Grant[] {
  return [...list].sort((a, b) => Number(b.effective) - Number(a.effective) || b.created_at.localeCompare(a.created_at))
}

/** 日期输入（YYYY-MM-DD，本地时区）→ 当天 23:59:59 的 RFC3339；空串为长期有效（null）；不合法为 undefined */
export function expiryFromDate(value: string): string | null | undefined {
  if (value === '') return null
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return undefined
  const d = new Date(`${value}T23:59:59`)
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString()
}

/** 新授权表单的校验：返回字段错误；没有错误为空对象 */
export function grantFormErrors(f: { nodeId: string; expiry: string; note: string }, now: Date): Record<string, string> {
  const errors: Record<string, string> = {}
  if (!f.nodeId) errors.node_id = '请选一个节点'
  const exp = expiryFromDate(f.expiry)
  if (exp === undefined) errors.expires_at = '到期日期格式不对'
  else if (exp !== null && new Date(exp).getTime() <= now.getTime()) errors.expires_at = '到期日要晚于今天'
  if ([...f.note.trim()].length > GRANT_NOTE_MAX) errors.note = `备注最多 ${GRANT_NOTE_MAX} 个字`
  return errors
}

/** 节点选项里已授权（有效）的不再给选 */
export function grantableNodes<N extends { id: string }>(nodes: readonly N[], grants: readonly Grant[]): N[] {
  const held = new Set(grants.filter((g) => g.effective).map((g) => g.node_id))
  return nodes.filter((n) => !held.has(n.id))
}

