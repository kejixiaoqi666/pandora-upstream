import { EMPTY_VALUE, formatBytes, formatDateTime, formatMbps, trimDecimals } from '../../../core/format'
import { isPermanent, planKind, quotaTraffic, trafficQuota } from './logic'
import { parseSpeedKbps, parseTrafficGiB } from './overrides'
import type { SubscriptionRow } from './schemas'
import { GiB, isoToLocalInput, localToRFC3339, periodEndProblem } from './sub-edit'

// 后台「调整」表单（POST v1/subscriptions/{id}/adjust，Go subscription service/admin_adjust.go）：一屏改多项，
// 只提交改了的项。字段键与后端 422 的 fields 键一致。

/** 三态：跟随套餐 / 填具体值 / 不限 */
export type AdjustMode = 'plan' | 'limit' | 'unlimited'

export type AdjustForm = {
  plan: string
  trafficMode: AdjustMode
  trafficGiB: string
  usedGiB: string
  periodEnd: string
  speedMode: AdjustMode
  speedMbps: string
  devicesMode: AdjustMode
  devices: string
  note: string
}

export type AdjustKey = 'plan_id' | 'traffic' | 'used_bytes' | 'period_end' | 'throttle_kbps' | 'device_limit' | 'admin_note'

export type AdjustRow = { key: AdjustKey; label: string; before: string; after: string }

/**
 * 订阅「操作」菜单里改成「调整」快捷方式的单项（4.7，用户 2026-11-12 定）：点了打开「调整」并定位到这一项，
 * 与「调整」走同一个提交。菜单项的名字与灰着的条件不变（detail.ts 的 subActions）。
 */
export const ADJUST_SHORTCUTS = {
  plan: 'plan_id',
  period: 'period_end',
  cycleTraffic: 'traffic',
  speed: 'throttle_kbps',
  devices: 'device_limit',
} as const satisfies Record<string, AdjustKey>

export type AdjustShortcut = keyof typeof ADJUST_SHORTCUTS

export const isAdjustShortcut = (key: string): key is AdjustShortcut => key in ADJUST_SHORTCUTS

export type AdjustCtx = {
  now: Date
  /** 套餐 id → 名字（读不到时显示 id 前 8 位） */
  planName: (id: string) => string
}

type Sub = Pick<
  SubscriptionRow,
  | 'plan_id'
  | 'status'
  | 'quotas'
  | 'current_period_end'
  | 'permanent'
  | 'traffic_override'
  | 'traffic_override_bytes'
  | 'plan_traffic_bytes'
  | 'throttle_override_kbps'
  | 'plan_throttle_kbps'
  | 'device_limit_override'
  | 'plan_max_devices'
>

const USED_MSG = '已用流量须在 0 到 1048576 GiB 之间'
const DEVICES_MSG = '设备数须在 1 到 1000 之间；不限、跟随套餐用上面的选项'
const MAX_USED_BYTES = 2 ** 50
const NOTE_MAX = 2000

const gibText = (bytes: number) => trimDecimals(bytes / GiB, 3)

/** 这一份是一次性套餐（流量是总量，没有「跟随套餐」一档） */
export const isOneTime = (s: Pick<SubscriptionRow, 'quotas'>) => planKind(s) === 'one_time'

/** 到期能不能在这里改：同「改到期」，只对生效中、不是永久的 */
export const periodEditable = (s: Pick<SubscriptionRow, 'status' | 'permanent'>) =>
  s.status === 'active' && !isPermanent(s)

/** 用订阅行与属主的后台备注填表单初值 */
export function initialAdjustForm(s: Sub, note: string | null): AdjustForm {
  const q = trafficQuota(s.quotas)
  let trafficMode: AdjustMode = s.traffic_override
  let trafficGiB = s.traffic_override === 'limit' && s.traffic_override_bytes !== null ? gibText(s.traffic_override_bytes) : ''
  if (isOneTime(s)) {
    const limit = q?.limit ?? null
    trafficMode = limit === null ? 'unlimited' : 'limit'
    trafficGiB = limit === null ? '' : gibText(limit)
  }
  const kbps = s.throttle_override_kbps
  const dev = s.device_limit_override
  return {
    plan: s.plan_id,
    trafficMode,
    trafficGiB,
    usedGiB: q ? gibText(q.consumed) : '',
    periodEnd: s.current_period_end ? isoToLocalInput(s.current_period_end) : '',
    speedMode: kbps === null ? 'plan' : kbps === 0 ? 'unlimited' : 'limit',
    speedMbps: kbps !== null && kbps > 0 ? String(kbps / 1000) : '',
    devicesMode: dev === null ? 'plan' : dev === 0 ? 'unlimited' : 'limit',
    devices: dev !== null && dev > 0 ? String(dev) : '',
    note: note ?? '',
  }
}

type Parsed<T> = { ok: true; value: T } | { ok: false; error: string }
const ok = <T>(value: T): Parsed<T> => ({ ok: true, value })
const bad = <T>(error: string): Parsed<T> => ({ ok: false, error })

function trafficOf(f: AdjustForm): Parsed<{ mode: AdjustMode; limit_bytes: number | null }> {
  if (f.trafficMode !== 'limit') return ok({ mode: f.trafficMode, limit_bytes: null })
  const p = parseTrafficGiB(f.trafficGiB)
  return 'error' in p ? bad(p.error) : ok({ mode: 'limit', limit_bytes: p.bytes })
}

function usedOf(f: AdjustForm): Parsed<number> {
  const text = f.usedGiB.trim()
  if (!/^\d+(\.\d+)?$/.test(text)) return bad(USED_MSG)
  const bytes = Math.round(Number(text) * GiB)
  return Number.isSafeInteger(bytes) && bytes <= MAX_USED_BYTES ? ok(bytes) : bad(USED_MSG)
}

function speedOf(f: AdjustForm): Parsed<number | null> {
  if (f.speedMode === 'plan') return ok(null)
  if (f.speedMode === 'unlimited') return ok(0)
  const p = parseSpeedKbps(f.speedMbps)
  return 'error' in p ? bad(p.error) : ok(p.kbps)
}

function devicesOf(f: AdjustForm): Parsed<number | null> {
  if (f.devicesMode === 'plan') return ok(null)
  if (f.devicesMode === 'unlimited') return ok(0)
  const text = f.devices.trim()
  if (!/^\d+$/.test(text)) return bad(DEVICES_MSG)
  const n = Number(text)
  return n >= 1 && n <= 1000 ? ok(n) : bad(DEVICES_MSG)
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

function trafficText(t: { mode: AdjustMode; limit_bytes: number | null }, s: Sub): string {
  if (t.mode === 'unlimited') return '不限'
  if (t.mode === 'limit' && t.limit_bytes !== null) return formatBytes(t.limit_bytes)
  return `跟随套餐（${s.plan_traffic_bytes === null ? '不限' : formatBytes(s.plan_traffic_bytes)}）`
}
const speedText = (k: number | null, s: Sub) =>
  k === null ? `跟随套餐（${s.plan_throttle_kbps ? formatMbps(s.plan_throttle_kbps) : '不限速'}）` : k === 0 ? '不限速' : formatMbps(k)
const devicesText = (n: number | null, s: Sub) =>
  n === null ? `跟随套餐（${s.plan_max_devices ? `${s.plan_max_devices} 台` : '不限'}）` : n === 0 ? '不限' : `${n} 台`
const noteText = (v: string) => (v.trim() === '' ? '（空）' : v.trim().length > 40 ? `${v.trim().slice(0, 40)}…` : v.trim())

/**
 * 比较初值与当前表单：只有改了的项进请求体与差异表；不合法的项进 errors（不发请求）。
 * 「改了」按解析后的值比，不按字符串（30 与 30.0 是同一个值）。初值本身解析不出的项（如没有流量配额）只要没动就不算改。
 */
export function adjustDiff(
  s: Sub,
  initial: AdjustForm,
  form: AdjustForm,
  ctx: AdjustCtx,
): { body: Record<string, unknown>; rows: AdjustRow[]; errors: Partial<Record<AdjustKey, string>> } {
  const body: Record<string, unknown> = {}
  const rows: AdjustRow[] = []
  const errors: Partial<Record<AdjustKey, string>> = {}
  const add = (key: AdjustKey, label: string, before: string, after: string, value: unknown, bodyKey: string = key) => {
    body[bodyKey] = value
    rows.push({ key, label, before, after })
  }
  // 一项：初值与当前值各解析一次，字符串没动就跳过（初值可能本来就不合法）
  const item = <T>(key: AdjustKey, touched: boolean, parse: (f: AdjustForm) => Parsed<T>, onChange: (before: Parsed<T>, after: T) => void) => {
    if (!touched) return
    const after = parse(form)
    if (!after.ok) {
      errors[key] = after.error
      return
    }
    const before = parse(initial)
    if (before.ok && same(before.value, after.value)) return
    onChange(before, after.value)
  }

  if (form.plan !== initial.plan) {
    add('plan_id', '套餐', ctx.planName(initial.plan), ctx.planName(form.plan), form.plan)
  }
  item('traffic', form.trafficMode !== initial.trafficMode || form.trafficGiB !== initial.trafficGiB, trafficOf, (b, a) => {
    add('traffic', isOneTime(s) ? '流量（总量）' : '每期流量', b.ok ? trafficText(b.value, s) : EMPTY_VALUE, trafficText(a, s), a)
  })
  if (form.usedGiB !== initial.usedGiB) {
    if (!trafficQuota(s.quotas)) errors.used_bytes = '这一份没有流量配额'
    else
      item('used_bytes', true, usedOf, (b, a) => {
        add('used_bytes', '已用流量', b.ok ? formatBytes(b.value) : EMPTY_VALUE, formatBytes(a), a)
      })
  }
  if (form.periodEnd !== initial.periodEnd) {
    const iso = localToRFC3339(form.periodEnd)
    const problem = iso ? periodEndProblem(iso, ctx.now) : '请填到期时间'
    if (!periodEditable(s)) errors.period_end = '只能改正在生效、不是永久的订阅'
    else if (problem || !iso) errors.period_end = problem ?? '请填到期时间'
    else add('period_end', '到期时间', s.current_period_end ? formatDateTime(s.current_period_end) : EMPTY_VALUE, formatDateTime(iso), iso)
  }
  item('throttle_kbps', form.speedMode !== initial.speedMode || form.speedMbps !== initial.speedMbps, speedOf, (b, a) => {
    add('throttle_kbps', '限速', b.ok ? speedText(b.value, s) : EMPTY_VALUE, speedText(a, s), { throttle_kbps: a }, 'speed')
  })
  item('device_limit', form.devicesMode !== initial.devicesMode || form.devices !== initial.devices, devicesOf, (b, a) => {
    add('device_limit', '设备数', b.ok ? devicesText(b.value, s) : EMPTY_VALUE, devicesText(a, s), { limit: a }, 'devices')
  })
  if (form.note.trim() !== initial.note.trim()) {
    if (form.note.trim().length > NOTE_MAX) errors.admin_note = '备注最多 2000 个字'
    else add('admin_note', '后台备注', noteText(initial.note), noteText(form.note), form.note.trim())
  }
  return { body, rows, errors }
}

/**
 * 后端提交时只改自己、没有连带变化的项（Go AdminAdjust 逐项核过）：只改其中一项时就地写「现在 → 改成」，一步提交。
 * 换套餐（流量、限速、设备都可能跟着变）、改到期、多项一起改仍先预览（xiaobai 12-24 交主线程定）。
 */
const ALONE: ReadonlySet<AdjustKey> = new Set(['traffic', 'used_bytes', 'throttle_kbps', 'device_limit', 'admin_note'])

type AdjustDiff = ReturnType<typeof adjustDiff>

/** 这次改动会让流量当场用完（用完就断网）：改小了流量，或把已用改到了能用的总量以上 */
export function runsOut(s: Sub, diff: AdjustDiff): boolean {
  const q = trafficQuota(s.quotas)
  const traffic = diff.body.traffic as { mode: AdjustMode; limit_bytes: number | null } | undefined
  const used = diff.body.used_bytes as number | undefined
  if (!q || (!traffic && used === undefined)) return false
  const limit = !traffic ? q.limit : traffic.mode === 'plan' ? s.plan_traffic_bytes : traffic.limit_bytes
  return limit !== null && (used ?? q.consumed) >= limit + quotaTraffic(q).bonus
}

/** 能不能不经预览直接提交；还没动任何一项时按打开时定位的那一项算 */
export function submitsDirectly(s: Sub, diff: AdjustDiff, focus: AdjustKey | null): boolean {
  const keys = [...diff.rows.map((r) => r.key), ...(Object.keys(diff.errors) as AdjustKey[])]
  if (keys.length === 0) return focus !== null && ALONE.has(focus)
  return keys.length === 1 && ALONE.has(keys[0]!) && !runsOut(s, diff)
}
