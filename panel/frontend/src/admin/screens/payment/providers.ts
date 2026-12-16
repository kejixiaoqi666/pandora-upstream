// 支付渠道列表：开关状态、排序、行菜单、类型与费率、标签与说明（12-07 从 billing/logic.ts 拆出，只搬不改）

import { agoText, formatDateTime, formatMoney, relativeTime } from '../../../core/format'
import type { Tone } from '../users/logic'
import type { Provider, ProviderTest, SecretInfo } from '../billing/schemas'
import { isOffline, methodLabel } from '../billing/logic'
import { adapterLabel, effectiveMethods, feeLabel, isEditableProvider } from './provider-form'

// ===========================================================================
// 支付渠道（PAY-009）：开关只动 accepting_new，「完全停用」才动 enabled
// ===========================================================================
export type ProviderMode = 'on' | 'paused' | 'off'

export function supportsRoutingRole(p: Provider): boolean {
  return !isOffline(p) && p.adapter === 'epay' && effectiveMethods(p).some((method) => method === 'wxpay' || method === 'alipay')
}

export function providerMode(p: Pick<Provider, 'enabled' | 'accepting_new'>): ProviderMode {
  if (!p.enabled) return 'off'
  return p.accepting_new ? 'on' : 'paused'
}

/** 把某个渠道在列表里挪一位，返回新的代码顺序；已在头 / 尾或找不到返回 null */
export function moveCode(rows: readonly { code: string }[], code: string, dir: -1 | 1): string[] | null {
  const codes = rows.map((r) => r.code)
  const i = codes.indexOf(code)
  const j = i + dir
  if (i < 0 || j < 0 || j >= codes.length) return null
  ;[codes[i], codes[j]] = [codes[j]!, codes[i]!]
  return codes
}

/** 开 = 收新单，关 = 停止新单但回调照常（设计的「停用」）；完全停用连回调也不处理 */
export function toggleBody(target: ProviderMode): { enabled: boolean; accepting_new: boolean } {
  if (target === 'on') return { enabled: true, accepting_new: true }
  if (target === 'paused') return { enabled: true, accepting_new: false }
  return { enabled: false, accepting_new: false }
}

export function todayLabel(today: number): string {
  return formatMoney(today)
}

/** 渠道列表上方的统计（不含系统内置的 offline） */
export type ProviderRowKey = 'up' | 'down' | 'test' | 'copyUrl' | 'off'

/**
 * 行末「⋯」菜单：排序、测试连通、复制回调地址、完全停用。不能做的项照样列出，右侧直接写原因（不藏进悬停提示）。
 * 系统内置的线下收款没有菜单（返回空）。
 */
export function providerRowEntries(p: Provider, rows: readonly Pick<Provider, 'id'>[]): Array<{ key: ProviderRowKey; label: string; reason: string | null; danger?: true }> {
  if (isOffline(p)) return []
  const mode = providerMode(p)
  return [
    { key: 'up', label: '上移', reason: rows[0]?.id === p.id ? '已在最前' : null },
    { key: 'down', label: '下移', reason: rows[rows.length - 1]?.id === p.id ? '已在最后' : null },
    { key: 'test', label: '测试连通', reason: !isEditableProvider(p) ? '这类渠道不支持' : p.has_credentials ? null : '还没配置凭据' },
    { key: 'copyUrl', label: '复制回调地址', reason: p.notify_url ? null : '还没有回调地址' },
    { key: 'off', label: '完全停用…', reason: mode === 'off' ? '已经停用' : null, danger: true },
  ]
}

/** 类型标签：offline 是「内置」，其余按 adapterLabel */
export function providerKind(p: Pick<Provider, 'code' | 'adapter'>): string {
  if (isOffline(p)) return '内置'
  return adapterLabel(p.adapter)
}

export function rateLabel(rate: number | null): string {
  return rate === null ? '—' : `${(rate * 100).toFixed(1)}%`
}

type Route = NonNullable<Provider['routes']>[number]
const health = {
  healthy: { label: '正常', tone: 'ok' },
  degraded: { label: '已降级', tone: 'warn' },
  paused: { label: '已暂停', tone: 'bad' },
  recovering: { label: '恢复中', tone: 'warn' },
} as const

export function routeView(r: Route) {
  return {
    ...health[r.state],
    method: methodLabel(r.method),
    sample: r.samples ? `近期独立用户 ${r.successes}/${r.samples} 成功` : '近期暂无有效样本',
    issue: [r.last_issue_at && `最近异常 ${formatDateTime(r.last_issue_at)}`, r.reason].filter(Boolean).join(' · '),
  }
}

/** 渠道名后的标签：收单状态 + 缺的配置；offline 没有标签 */
/**
 * 渠道行的状态标签，最多一个（12-06 列表行每件事只说一次）：常态不标；「停止收新单」开关已经看得出，不再标。
 * 按要紧程度取第一个：完全停用 > 未配置凭据 > 未配置 Webhook 密钥。
 */
export function providerTag(p: Provider): { label: string; tone: Tone } | null {
  if (isOffline(p)) return null
  if (providerMode(p) === 'off') return { label: '已完全停用', tone: 'danger' }
  if (!p.has_credentials) return { label: '未配置凭据', tone: 'warn' }
  if ((p.adapter === 'btcpay' || p.adapter === 'coinbase') && !p.has_webhook_secret) return { label: '缺 Webhook 密钥', tone: 'warn' }
  return null
}

/**
 * 各渠道都一样的最低付款不逐行写（12-06）：出现最多、且至少两个渠道相同的那个值算「常见值」，只写和它不同的。
 * 线下收款不参与；没有出现两次以上的值时返回 null（每行照写）。
 */
export function commonMinAmount(rows: readonly Pick<Provider, 'code' | 'min_amount'>[]): number | null {
  const counts = new Map<number, number>()
  for (const r of rows) if (!isOffline(r)) counts.set(r.min_amount, (counts.get(r.min_amount) ?? 0) + 1)
  let best: number | null = null
  let bestN = 1
  for (const [v, n] of counts) if (n > bestN) [best, bestN] = [v, n]
  return best
}

/** 密钥输入框下的说明：「已设置 · 末 4 位 1234 · 11-30 08:00 由 a@example.com 修改」；没设返回 undefined */
export function secretLine(info: SecretInfo | null): string | undefined {
  if (!info) return undefined
  const parts = ['已设置']
  if (info.last4) parts.push(`末 4 位 ${info.last4}`)
  if (info.updated_at) parts.push(`${formatDateTime(info.updated_at)}${info.updated_by ? ` 由 ${info.updated_by}` : ''} 修改`)
  return `${parts.join(' · ')}；留空表示不改`
}

/** 测试连通的结果一句话：通了写耗时，没通写原因，渠道原话放在后面 */
export function providerTestText(r: ProviderTest): { text: string; tone: Tone } {
  const said = r.gateway_message ? `；渠道返回「${r.gateway_message}」` : ''
  if (r.ok) return { text: `连通，耗时 ${r.latency_ms} ms${said}`, tone: 'ok' }
  return { text: `没连通：${r.reason || '原因未知'}（${r.latency_ms} ms）${said}`, tone: 'danger' }
}

/** 渠道行第二行：类型、支付方式、（与常见值不同的）最低付款、手续费、最近回调；线下收款只写类型 */
export function providerNote(p: Provider, now: Date, commonMin: number | null = null): { text: string; tone: Tone } {
  if (isOffline(p)) return { text: providerKind(p), tone: 'neutral' }
  const mode = providerMode(p)
  const parts: string[] = [providerKind(p)]
  if (mode === 'off') parts.push('回调也不处理')
  if (p.adapter === 'epay') {
    const methods = effectiveMethods(p).filter((m) => !p.routes?.some((r) => r.method === m))
    if (methods.length > 0) parts.push(methods.map(methodLabel).join(' / '))
  }
  if (p.min_amount > 0 && p.min_amount !== commonMin) parts.push(`最低付款 ${formatMoney(p.min_amount)}`)
  const fee = feeLabel(p)
  if (fee) parts.push(fee)
  parts.push(p.last_callback_at ? `最近回调 ${agoText(relativeTime(p.last_callback_at, now))}` : '尚无回调')
  const tone: Tone = mode === 'off' ? 'danger' : 'neutral'
  return { text: parts.join(' · '), tone }
}
