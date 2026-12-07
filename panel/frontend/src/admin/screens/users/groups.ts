// 用户组：删除前的拦截与「被引用」列、设备策略、分配下拉与停用 / 删除说明（12-07 从 logic.ts 拆出，只搬不改）

import type { UserGroup } from './queries'

// ===========================================================================
// 用户组：删除前的拦截与「被引用」列（后端 409 的情况，按同样的先后顺序）
// 专属价格不拦：没卖过的随组删除，卖过的由后端 409 拒绝（提示改用停用）
// ===========================================================================
export function groupBlocker(g: Pick<UserGroup, 'users' | 'plans' | 'coupons' | 'exclusive_pools'>): string | null {
  // R104：与后端 409 同一顺序，先看权限组名单（删了会让那个池悄悄对所有人开放）
  const pool = g.exclusive_pools[0]
  if (pool) return `权限组「${pool.name}」限定了这个组，先在权限组里把它移出名单`
  if (g.users > 0) return `组内还有 ${g.users} 位用户，先把他们移出去`
  if (g.plans > 0) return `还有 ${g.plans} 个套餐按这个组控制可见性，先解除`
  if (g.coupons > 0) return `还有 ${g.coupons} 张优惠券限定了这个组，先解除`
  return null
}

/** R104「可用权限组」列：把这个组列入限定名单的池；空 = 只能用未限定的池（显示「—」，悬停说明） */
export const EXCLUSIVE_NONE_HINT = '只能用未限定的权限组'

export const exclusivePoolsLabel = (g: Pick<UserGroup, 'exclusive_pools'>) => (g.exclusive_pools.length ? g.exclusive_pools.map((p) => p.name).join('、') : '—')

/**
 * POST v1/settings/device-limit 的请求体：strict 才带 grace；R103 的 window_minutes 省略 = 不改，只在改了时带。
 * 宽容值不合法时返回 null（页面在输入框下提示）
 */
export function devicePolicyBody(form: { mode: 'loose' | 'strict'; grace: string; window: number }, savedWindow: number): Record<string, unknown> | null {
  const g = Number(form.grace.trim())
  if (form.mode === 'strict' && !(form.grace.trim() !== '' && Number.isInteger(g) && g >= 0 && g <= 5)) return null
  return { mode: form.mode, ...(form.mode === 'strict' ? { grace: g } : {}), ...(form.window !== savedWindow ? { window_minutes: form.window } : {}) }
}

/** 设备策略改完即存的表单（窗口用字符串，和下拉的值一致） */
export interface DevicePolicyForm {
  mode: 'loose' | 'strict'
  grace: string
  window: string
}

/** 改完即存用：没有改动给 null，宽容值不合法给错误，其余同 `devicePolicyBody` */
export function devicePolicyAutoBuild(form: DevicePolicyForm, saved: DevicePolicyForm): { body: Record<string, unknown> } | { errors: Record<string, string> } | null {
  const same = form.mode === saved.mode && form.window === saved.window && (form.mode !== 'strict' || form.grace.trim() === saved.grace)
  if (same) return null
  const body = devicePolicyBody({ mode: form.mode, grace: form.grace, window: Number(form.window) }, Number(saved.window))
  return body ? { body } : { errors: { grace: '宽容值是 0 到 5 的整数' } }
}

export function groupRefs(g: Pick<UserGroup, 'plans' | 'coupons'>): string {
  const parts = [g.plans && `套餐 ${g.plans}`, g.coupons && `优惠券 ${g.coupons}`].filter(Boolean)
  return parts.length ? parts.join(' · ') : '—'
}

/** 停用组在下拉里的后缀 */
export const GROUP_DISABLED_SUFFIX = '（已停用）'

/** 下拉、勾选项里一个组的显示名：停用的组加「（已停用）」 */
export const groupOptionLabel = (g: { name: string; status: string }): string => (g.status === 'disabled' ? `${g.name}${GROUP_DISABLED_SUFFIX}` : g.name)

/**
 * 分配 / 选择类下拉的候选：隐藏停用组，但 keep 里的（当前已选的值）照样保留，不能把已有引用丢掉或显示成空。
 * 筛选类下拉不用它（停用组里还有成员，要能筛出来）。保持原顺序。
 */
export function assignableGroups<T extends { id: string; status: string }>(groups: readonly T[], keep: readonly string[] = []): T[] {
  return groups.filter((g) => g.status !== 'disabled' || keep.includes(g.id))
}

/** 停用确认的正文 */
export const GROUP_DISABLE_NOTICE = '已有成员不受影响，照样看到这个组的套餐、权限组和订阅域名。停用后不能再把用户加进这个组，后台各处的分配下拉里也不再出现它；可以随时重新启用。'

/** 删组确认的正文 */
export const GROUP_DELETE_NOTICE = '删除后无法恢复。这个组已经没有成员，也没有套餐或优惠券引用它。'
