// 权限组：状态、标签与删除拦截、表单与请求体（12-07 从 infra.ts 拆出，只搬不改）

import { EMPTY_VALUE } from '../../../core/format'
import type { Tone } from './logic'
import type { Pool, PoolStatus } from './schemas'

// ---------------------------------------------------------------------------
// 权限组
// ---------------------------------------------------------------------------
export const POOL_STATUS: Readonly<Record<PoolStatus, { label: string; tone: Tone }>> = {
  active: { label: '启用', tone: 'neutral' },
  draining: { label: '排空中', tone: 'warn' },
  disabled: { label: '已停用', tone: 'neutral' },
}

/** 「绑定套餐」：套餐名用「、」连接，没有显示「—」 */
export const planNamesLabel = (p: Pick<Pool, 'plan_names'>) => (p.plan_names.length ? p.plan_names.join('、') : EMPTY_VALUE)

/**
 * 权限组名称旁的标签（12-06 减法：卡片改成表格行，每张卡下的整句提示删掉，只标例外）：
 * 绑了套餐但组里没有在役节点 → 「没有节点」（套餐用户拿不到线路）；没绑套餐 → 「没绑套餐」（暂不服务套餐用户）；非启用状态照写。
 */
export function poolFlags(p: Pick<Pool, 'plan_names' | 'active_nodes' | 'status'>): Array<{ label: string; tone: Tone; hint: string }> {
  const out: Array<{ label: string; tone: Tone; hint: string }> = []
  if (p.status !== 'active') out.push({ ...POOL_STATUS[p.status], hint: '不能再绑进新套餐，已有绑定照常下发' })
  if (p.plan_names.length > 0 && p.active_nodes === 0) out.push({ label: '没有节点', tone: 'warn', hint: '绑定的套餐用户拿不到线路：在节点详情「设置 › 访问」里把节点归入这个组' })
  // 没绑套餐不挂标签：「绑定套餐」列的「—」已经说了（12-06）
  return out
}

/** 设计稿显示「仅限 A、B」；没有限定为 null */
export const poolGroupsLabel = (p: Pick<Pool, 'allowed_user_groups'>) => (p.allowed_user_groups.length ? `仅限 ${p.allowed_user_groups.map((g) => g.name).join('、')}` : null)

/**
 * 契约：nodes > 0 或 plans > 0 时删除直接禁用，原因写在菜单项上（12-06：原来只在 title 里，看不到）；
 * 模板、发布记录、未用令牌这三种只有后端知道，靠 409 的消息。归档套餐不挡，删池时一起解绑（帮助里写）
 */
export function poolDeleteBlock(p: Pick<Pool, 'nodes' | 'plans'>): string | null {
  if (p.nodes > 0) return `还有 ${p.nodes} 个节点`
  if (p.plans > 0) return `绑着 ${p.plans} 个套餐`
  return null
}

export interface PoolForm {
  name: string
  code: string
  region: string
  status: PoolStatus
  /** R104「仅限用户组」名单（用户组 id）；空 = 不限定 */
  groupIds: string[]
}

export const emptyPoolForm = (): PoolForm => ({ name: '', code: '', region: '', status: 'active', groupIds: [] })

export const poolFormFrom = (p: Pool): PoolForm => ({ name: p.name, code: p.code, region: p.region, status: p.status, groupIds: p.allowed_user_groups.map((g) => g.id) })

const sameIds = (a: readonly string[], b: readonly string[]) => a.length === b.length && [...a].sort().join() === [...b].sort().join()

/**
 * POST v1/node-pools：name 必填，code 留空由后端从名字派生；status 被后端忽略，不传。
 * R104：只在真的限定了用户组时才带 allowed_user_group_ids
 */
export function createPoolBody(f: PoolForm): Record<string, unknown> {
  return {
    name: f.name.trim(),
    ...(f.code.trim() ? { code: f.code.trim() } : {}),
    ...(f.region.trim() ? { region: f.region.trim() } : {}),
    ...(f.groupIds.length ? { allowed_user_group_ids: f.groupIds } : {}),
  }
}

/** 编辑后这次保存是否会改动「仅限用户组」名单 */
export const poolGroupsChanged = (p: Pick<Pool, 'allowed_user_groups'>, f: Pick<PoolForm, 'groupIds'>) =>
  !sameIds(
    p.allowed_user_groups.map((g) => g.id),
    f.groupIds,
  )

/**
 * POST v1/node-pools/{id}：空串 = 不改，所以只带改了且非空的字段（名称与地区都清不空）；code 被后端忽略，不传。
 * R104 名单省略 = 不改、[] = 取消限定，只在名单真的变了才带。没改动返回 null
 */
export function patchPoolBody(p: Pool, f: PoolForm): Record<string, unknown> | null {
  const body: Record<string, unknown> = {}
  if (poolGroupsChanged(p, f)) body.allowed_user_group_ids = f.groupIds
  if (f.name.trim() && f.name.trim() !== p.name) body.name = f.name.trim()
  if (f.region.trim() && f.region.trim() !== p.region) body.region = f.region.trim()
  if (f.status !== p.status) body.status = f.status
  return Object.keys(body).length ? body : null
}
