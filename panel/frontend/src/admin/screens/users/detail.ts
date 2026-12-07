import type { ProfileIpActivity, SubscriptionRow, UserRow } from './queries'
import {
  currentSubscription,
  extendableSubscriptions,
  isLive,
  isOrderTarget,
  isPermanent,
  planKind,
  rotatableSubscriptions,
  subExpiryView,
  trafficQuota,
  USER_STATUS_VIEW,
  type Tone,
} from './logic'

// 用户列表与用户详情页（样稿 admin-v4 #p-users）的展示口径：纯函数，组件只负责摆放

// ===========================================================================
// 状态圆点（kit StatusDot 的四种 tone）
// ===========================================================================
export type DotTone = 'ok' | 'warn' | 'off' | 'bad'

/** 标签色 → 状态圆点：危险是 bad，中性与信息都是 off */
export function dotTone(tone: Tone): DotTone {
  if (tone === 'ok') return 'ok'
  if (tone === 'warn') return 'warn'
  if (tone === 'danger') return 'bad'
  return 'off'
}

/**
 * 列表「状态」列：账号正常但当前订阅已过期时写「已过期」（与「已过期」筛选的 sub_state 同口径），
 * 其余照账号状态
 */
export function listStatusView(u: Pick<UserRow, 'status' | 'current_subscription'>): { label: string; tone: Tone } {
  if (u.status === 'active' && u.current_subscription?.status === 'expired') return { label: '已过期', tone: 'warn' }
  return USER_STATUS_VIEW[u.status]
}

// ===========================================================================
// 详情页头的「续费这一份 / 加流量」：作用在当前生效的那份
// ===========================================================================
type SubPick = Pick<SubscriptionRow, 'status' | 'current_period_end'>

/** 生效中的订阅里到期最晚的那份（多份时取它；没有生效中的返回 undefined） */
export function liveTarget<T extends SubPick>(subs: readonly T[]): T | undefined {
  return currentSubscription(subs.filter((s) => isLive(s.status)))
}

export const NO_LIVE_REASON = '没有生效中的订阅'

/** 页头两个按钮的目标、续费按钮的文案（一次性写「给这份开单」）与禁用原因 */
export function headerTarget<T extends SubPick & Pick<SubscriptionRow, 'quotas'>>(
  subs: readonly T[],
): { target: T | undefined; renewLabel: string; reason: string | null } {
  const target = liveTarget(subs)
  if (!target) return { target: undefined, renewLabel: '续费这一份', reason: NO_LIVE_REASON }
  return { target, renewLabel: planKind(target) === 'one_time' ? '给这份开单' : '续费这一份', reason: null }
}

// ===========================================================================
// 订阅表每行的「操作」菜单：哪些能点、不能点的原因（与原订阅卡同口径）
// ===========================================================================
export type SubActionKey =
  | 'adjust'
  | 'extend'
  | 'period'
  | 'traffic'
  | 'reset'
  | 'quota'
  | 'devices'
  | 'cycleTraffic'
  | 'speed'
  | 'plan'
  | 'order'
  | 'reveal'
  | 'rotate'
  | 'terminate'

export interface SubAction {
  key: SubActionKey
  label: string
  /** null 表示可点；否则是灰着时写在菜单项右侧的原因 */
  reason: string | null
}

type SubFull = Pick<SubscriptionRow, 'id' | 'status' | 'current_period_end' | 'permanent' | 'quotas'>

/** 一份订阅的全部操作，顺序即菜单顺序；all 是这个用户的全部订阅（换发链接的候选要看全体） */
export function subActions(s: SubFull, all: readonly SubFull[], now: Date): SubAction[] {
  const perm = isPermanent(s)
  const active = s.status === 'active'
  const extendable = !perm && extendableSubscriptions([s], now).length > 0
  const quota = trafficQuota(s.quotas)
  const rotatable = rotatableSubscriptions(all).some((r) => r.id === s.id)
  const oneTime = planKind(s) === 'one_time'
  return [
    // 调整：一屏改套餐、流量、已用、到期、限速、设备数与后台备注（AdjustDialog），逐项预览后一次提交
    { key: 'adjust', label: '调整', reason: isOrderTarget(s, now) ? null : '已过期满 30 天' },
    {
      key: 'extend',
      label: '加时长',
      reason: extendable ? null : perm ? '永久有效' : '已过期满 30 天',
    },
    { key: 'period', label: '改到期', reason: perm ? '永久有效' : active ? null : '不在生效中' },
    { key: 'traffic', label: '加流量', reason: isLive(s.status) ? null : '不在使用中' },
    { key: 'reset', label: '重置流量', reason: active ? null : '不在生效中' },
    { key: 'quota', label: '改流量上限', reason: !active ? '不在生效中' : quota ? null : '没有流量配额' },
    { key: 'devices', label: '改设备上限', reason: null },
    // 长期覆盖（迁移 00135）：每期流量只给订阅套餐（一次性的总量用「改流量上限」），限速都能设；新周期、续费后照样有效
    {
      key: 'cycleTraffic',
      label: '改每期流量',
      reason: oneTime ? '一次性套餐用「改流量上限」' : !isOrderTarget(s, now) ? '已过期满 30 天' : quota ? null : '没有流量配额',
    },
    { key: 'speed', label: '改限速', reason: isOrderTarget(s, now) ? null : '已过期满 30 天' },
    // 换套餐：只换套餐，到期、流量、已用、设备都不变；同类型才能换，由后端判
    { key: 'plan', label: '换套餐', reason: isOrderTarget(s, now) ? null : '已过期满 30 天' },
    {
      key: 'order',
      label: oneTime ? '给这份开单' : '续费这一份',
      reason: isOrderTarget(s, now) ? null : '已过期满 30 天',
    },
    // 复制订阅地址：行上没有凭据状态，吊销了的由后端回 404，对话框里提示先换发
    { key: 'reveal', label: '复制订阅地址', reason: null },
    { key: 'rotate', label: '换发订阅链接', reason: rotatable ? null : '先换发生效中的那份' },
    // 终止：立即到期、关续费、吊销链接；已终止（窗口已关）的由后端回 409
    { key: 'terminate', label: '终止订阅', reason: isOrderTarget(s, now) ? null : '已终止或已过期满 30 天' },
  ]
}

// ===========================================================================
// 资料页「当前套餐」卡的副行
// ===========================================================================
/** 「订阅套餐 · 新周期清零 · 27 天后到期」/「一次性套餐 · 不清零，用完即止 · 永久有效」 */
export function planMetaLine(s: Pick<SubscriptionRow, 'quotas' | 'current_period_end' | 'permanent'>, now: Date): string {
  const kind = planKind(s) === 'one_time' ? '一次性套餐 · 不清零，用完即止' : '订阅套餐 · 新周期清零'
  return `${kind} · ${subExpiryView(s, now).text}`
}

// ===========================================================================
// 风控页「最近登录 IP」：画像 ips[] 按最近一次出现倒序
// ===========================================================================
export function recentIps<T extends ProfileIpActivity>(ips: readonly T[]): T[] {
  return [...ips].sort((a, b) => new Date(b.last).getTime() - new Date(a.last).getTime())
}

// ===========================================================================
// 详情页签（整页 /users/list/<id>/<页签> 与工单里的用户抽屉 ?u=<页签> 共用）
// ===========================================================================
export type DetailTab = 'profile' | 'sub' | 'traffic' | 'orders' | 'legacy' | 'referral' | 'timeline' | 'risk' | 'access' | 'grants' | 'fetches'

export function isDetailTab(v: string | null | undefined): v is DetailTab {
  return v === 'profile' || v === 'sub' || v === 'traffic' || v === 'orders' || v === 'legacy' || v === 'referral' || v === 'timeline' || v === 'risk' || v === 'access' || v === 'grants' || v === 'fetches'
}

const DETAIL_TABS: ReadonlyArray<{ value: DetailTab; label: string }> = [
  { value: 'profile', label: '资料' },
  { value: 'sub', label: '订阅与设备' },
  { value: 'traffic', label: '流量' },
  { value: 'orders', label: '订单与余额' },
  { value: 'legacy', label: '历史订单' },
  { value: 'referral', label: '邀请与佣金' },
  { value: 'timeline', label: '操作记录' },
  { value: 'risk', label: '风控' },
  { value: 'grants', label: '独立节点' },
  { value: 'access', label: '节点访问' },
  { value: 'fetches', label: '订阅记录' },
]

/** 详情页显示哪些页签：「历史订单」（迁入的旧站订单）只给有这类订单的人看——总数还没读到或为 0 都不显示，
 *  除非地址本来就停在这个页签（手动打开或抽屉 ?u=legacy），那时照样显示，页签里写「没有」 */
export function visibleDetailTabs(legacyTotal: number | undefined, current: DetailTab): ReadonlyArray<{ value: DetailTab; label: string }> {
  if (current === 'legacy' || (legacyTotal ?? 0) > 0) return DETAIL_TABS
  return DETAIL_TABS.filter((t) => t.value !== 'legacy')
}

/** 「换套餐」的候选（与 subscription service/admin_plan.go 同口径）：已发布（status active）、不是现在这个、
 *  与现在的套餐同类型且同流量重置方式；现在的套餐在目录里找不到时没有候选 */
export function changePlanCandidates<P extends { id: string; status: string; kind: string; traffic_reset: string }>(
  plans: readonly P[],
  currentPlanId: string,
): P[] {
  const from = plans.find((p) => p.id === currentPlanId)
  if (!from) return []
  return plans.filter((p) => p.status === 'active' && p.id !== from.id && p.kind === from.kind && p.traffic_reset === from.traffic_reset)
}
