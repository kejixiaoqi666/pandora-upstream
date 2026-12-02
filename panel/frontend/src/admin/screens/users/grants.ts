import { useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'

// ---------------------------------------------------------------------------
// 独立节点：把某个节点单独授权给某个用户（后端 node 模块的 grantResponse）。
// 授权的节点只出现在他的订阅里、只放行他；他仍须有生效订阅，流量并入套餐流量。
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
  /** 这个节点自己的本月流量（00183，买的带限额）；null = 不限，流量记在放它的那份上 */
  traffic: z
    .object({
      limit_bytes: z.number(),
      used_bytes: z.number(),
      reset_at: z.string(),
    })
    .nullable(),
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
  return { label: '有效', tone: 'ok' }
}

/** 授权的流量一句：「本月 12G / 100G，12-05 清零」；不限额写「流量记在套餐里」 */
export function grantTrafficText(t: Grant['traffic']): string {
  if (t === null) return '流量记在套餐里'
  const g = (b: number) => {
    const v = b / 1024 ** 3
    return v >= 1024 ? `${Math.round((v / 1024) * 10) / 10}T` : v >= 1 ? `${Math.round(v * 10) / 10}G` : `${Math.round(b / 1024 ** 2)}M`
  }
  const d = new Date(t.reset_at)
  return `本月 ${g(t.used_bytes)} / ${g(t.limit_bytes)}，${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} 清零`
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

