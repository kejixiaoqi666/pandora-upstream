// 防御总览：时间窗、场景与结论文案、处置与等级、小时柱（12-07 从 logic.ts 拆出，只搬不改）

import { EMPTY_VALUE, formatDateTime } from '../../../core/format'
import type { TagTone } from '../../../ui'
import {
  DEFENSE_MODES,
  type AttentionSeverity,
  type DefenseAttention,
  type DefenseHour,
  type DefenseInbound,
  type DefenseMode,
  type DefenseSource,
  type SourceRisk,
} from './schemas'
import { MODE_LABEL } from './logic'
import { sortedEvidence } from './sources'

// ---------------------------------------------------------------------------
// 总览
// ---------------------------------------------------------------------------
export const WINDOWS: ReadonlyArray<readonly [number, string]> = [
  [24, '24 小时'],
  [72, '3 天'],
  [168, '7 天'],
  [720, '30 天'],
  [2160, '90 天'],
]

/** 后台「数据保留」里小时统计最少留 30 天：总览还没回来时窗口上限按它算 */
export const MIN_WINDOW_CAP_HOURS = 720

/** 能选的窗口：不超过小时统计现在的保留期（总览的 max_window_hours），超过的数据早已清掉 */
export const windowOptions = (maxHours: number): Array<{ value: string; label: string }> =>
  WINDOWS.filter(([h]) => h <= maxHours).map(([h, label]) => ({ value: String(h), label }))

/** 选中的窗口超过上限（后台调短了保留期）时，落到不超过上限的最长一档 */
export function clampWindow(hours: number, maxHours: number): number {
  if (hours <= maxHours) return hours
  return WINDOWS.reduce((best, [h]) => (h <= maxHours && h > best ? h : best), WINDOWS[0]![0])
}

const SCENARIO_LABEL: Readonly<Record<string, string>> = {
  reality_reject: 'Reality 校验失败',
  tls_garbage: 'TLS 乱码',
  handshake_reset: '握手被重置',
  slow_handshake: '慢握手',
  protocol_garbage: '协议乱码',
  auth_fail: '认证失败',
  replay_hit: '重放命中',
  fallback_abuse: '回落滥用',
  multi_port: '多端口探测',
  handshake_throttled: '握手被限速',
  syn_scan: '端口扫描（内核）',
  scanner_fp: '扫描工具指纹',
}

export const scenarioLabel = (name: string): string => SCENARIO_LABEL[name] ?? name

/** 场景对运维意味着什么：悬停在场景名上看；画像里的子原因（不是 TLS、SNI 不对、凭据轮换）在证据里另有一句 */
const SCENARIO_HINT: Readonly<Record<string, string>> = {
  reality_reject: '连上来的不是本节点的 Reality 客户端：不是 TLS、版本或 SNI 不对多半是扫描器直连，密钥 / 短 ID 不对多半是配错或过期的客户端。',
  tls_garbage: 'TLS 握手里收到格式不对的数据，常见于扫描器与主动探测。',
  handshake_reset: '握手做到一半被对方重置，主动探测的典型痕迹，也可能是网络抖动。',
  slow_handshake: '握手拖得很久不完成，可能在耗连接，也可能是很差的网络。',
  protocol_garbage: '握手完成后发来的不是协议数据，主动探测在试协议特征。',
  auth_fail: '协议对了、凭据不对：同一个凭据反复失败多是过期订阅在重试，凭据种类很多是在试密码。',
  replay_hit: '收到重放的握手数据，有人录下流量再发来探测。',
  fallback_abuse: '大量请求落到回落站点，有人在探回落背后是什么。',
  multi_port: '同一来源碰了本机多个端口，在找哪个端口开着代理。',
  handshake_throttled: '节点按级别对这个来源的握手限了速（L2 以上的结果，不是新的探测）。',
  syn_scan: '内核层判定的端口扫描：对没有监听的端口大量发 SYN。',
  scanner_fp: 'ClientHello 指纹与已知扫描工具一致（如 nmap、zgrab）。',
}

export const scenarioHint = (name: string): string => SCENARIO_HINT[name] ?? '节点报了面板不认识的场景，可能节点比面板新。'

// ---------------------------------------------------------------------------
// 结论层：需要你看的、每台节点一句话
// ---------------------------------------------------------------------------
export function severityTone(s: AttentionSeverity): TagTone {
  if (s === 'bad') return 'danger'
  if (s === 'warn') return 'warn'
  if (s === 'ok') return 'ok'
  return 'neutral'
}

const VERDICT_LABEL: Readonly<Record<string, string>> = {
  ok: '正常',
  offline: '失联',
  tripped: '防御熄火',
  breaker: '断路器拦截',
  rules_rejected: '拒收规则包',
  fw_helper_error: '内核层失败',
  fw_no_helper: '内核层未就绪',
  fw_truncated: '放行名单已满',
  settings_pending: '开关待应用',
  settings_unknown: '未应用开关',
}

export const verdictLabel = (code: string): string => VERDICT_LABEL[code] ?? '未知'

/** 「需要你看的」每条点过去的页面 */
export const ATTENTION_PATH: Readonly<Record<DefenseAttention['items'][number]['target'], string>> = {
  overview: '/security/nodeguard/overview',
  rules: '/security/nodeguard/rules',
  settings: '/security/nodeguard/settings',
}

/** 顶上只列「节点结论」表里没有的事；每台服务器的那几条（键以 server: 开头）与表里逐字相同，只留在表里 */
export const beyondServers = (a: DefenseAttention): DefenseAttention['items'] => a.items.filter((i) => !i.key.startsWith('server:'))

/** 结论表：有问题的排前面，同档照后端给的顺序 */
export function worstFirst<T extends { server_id: string }>(servers: readonly T[], verdicts: DefenseAttention['verdicts']): T[] {
  const rank = new Map(verdicts.map((v) => [v.server_id, ['bad', 'warn', 'info', 'ok'].indexOf(v.severity)]))
  return [...servers].sort((a, b) => (rank.get(a.server_id) ?? 3) - (rank.get(b.server_id) ?? 3))
}

/** 没有要看的事时的那一句：给出规则在不在跑，免得「什么都没有」被当成「什么都没做」 */
export function calmLine(a: DefenseAttention): string {
  const auto = a.auto_rules_24h > 0 ? `，24 小时内自动建了 ${a.auto_rules_24h} 条` : ''
  return `没有要处理的事。此刻 ${a.active_rules} 条规则在生效${auto}。`
}

/** 排行里每行的一句话原因：画像里加分最多的两条证据；分数被减分压到「低」时补上最大的那条减分，免得只看到加分却是 0 分；读不到画像就照实说 */
export function sourceReason(r: SourceRisk | null): string {
  if (r === null) return '读不到画像数据'
  const sorted = sortedEvidence(r)
  const up = sorted.filter((e) => e.points > 0)
  if (up.length === 0) return '没有加分的依据'
  const parts = up.slice(0, 2).map((e) => e.detail)
  const down = sorted.find((e) => e.points < 0)
  if (r.band === 'low' && down) parts.push(`但${down.detail}`)
  return parts.join('；')
}

/** 剩余时长：「3 小时」「2 天」「12 分钟」；已过期写「即将解除」 */
export function remainText(untilIso: string, now: Date): string {
  const ms = new Date(untilIso).getTime() - now.getTime()
  if (ms <= 60_000) return '即将解除'
  const min = Math.floor(ms / 60_000)
  if (min < 60) return `${min} 分钟`
  const hours = Math.floor(min / 60)
  if (hours < 48) return `${hours} 小时`
  return `${Math.floor(hours / 24)} 天`
}

/** 来源此刻的处置：有规则写规则与剩余时间，否则写节点给它升到的最高级别 */
export function dispositionOf(s: Pick<DefenseSource, 'rule' | 'max_level' | 'observe_only'>, now: Date): { label: string; tone: TagTone; title: string } {
  if (s.rule) {
    const kind = s.rule.level >= 5 ? 'L5 长期封禁' : 'L4 临时封禁'
    if (s.rule.permanent) return { label: `${kind} · 永久`, tone: 'danger', title: '永久规则，不会自己解除；要放行请在规则列表里撤销' }
    return { label: `${kind} · 剩 ${remainText(s.rule.expires_at, now)}`, tone: 'danger', title: `规则在 ${formatDateTime(s.rule.expires_at)} 自动解除；节点上 L${s.rule.level} 不是「强制执行」时只记账` }
  }
  if (s.max_level === 0) return { label: '未处置', tone: 'neutral', title: '节点只记录了它，没有升级过' }
  const title = s.observe_only ? '节点在仅观察档：只记账，没有真的处置' : '节点按级别处置过（限速、拖延）；没有封禁规则'
  return { label: s.observe_only ? `${levelLabel(s.max_level)} · 仅观察` : levelLabel(s.max_level), tone: levelTone(s.max_level), title }
}

/** 入站标签是节点 id；节点删了只剩 id */
export const inboundName = (i: Pick<DefenseInbound, 'inbound' | 'node_name'>): string => i.node_name || `已删除的节点 ${i.inbound.slice(0, 8)}`

export function levelLabel(level: number): string {
  switch (level) {
    case 0:
      return '观察'
    case 1:
      return 'L1 关注'
    case 2:
      return 'L2 降级'
    case 3:
      return 'L3 拖延'
    default:
      return `L${level}`
  }
}

export function levelTone(level: number): TagTone {
  if (level >= 3) return 'danger'
  if (level === 2) return 'warn'
  return 'neutral'
}

export interface Bar {
  /** 这根柱覆盖的第一个整点（ISO，UTC） */
  start: string
  /** 这根柱覆盖几个小时 */
  span: number
  events: number
  /** 0–100，最高的一根满格；有事件的至少 4，免得看不见 */
  pct: number
}

const HOUR_MS = 3_600_000

/** 柱子别太密：3 天内每小时一根，7 天内每 6 小时一根，更长每天一根 */
export const barSpanHours = (windowHours: number): number => (windowHours <= 72 ? 1 : windowHours <= 168 ? 6 : 24)

/**
 * 把库里「有事件才有行」的小时数据铺成连续的柱子：安静的小时补零，时间轴才是均匀的。
 * 柱子对齐到窗口末尾（当前整点）往回数，最后一根含当前这个小时。
 */
export function hourBars(hours: readonly DefenseHour[], windowHours: number, generatedAt: string): Bar[] {
  const span = barSpanHours(windowHours)
  const count = Math.ceil(windowHours / span)
  const lastHour = Math.floor(new Date(generatedAt).getTime() / HOUR_MS) * HOUR_MS
  const events = new Array<number>(count).fill(0)
  for (const h of hours) {
    const back = Math.floor((lastHour - new Date(h.hour).getTime()) / HOUR_MS / span)
    if (back >= 0 && back < count) events[count - 1 - back]! += h.events
  }
  const top = events.reduce((m, n) => Math.max(m, n), 0)
  return events.map((n, i) => ({
    start: new Date(lastHour - ((count - 1 - i) * span + (span - 1)) * HOUR_MS).toISOString(),
    span,
    events: n,
    pct: top === 0 || n === 0 ? 0 : Math.max(4, Math.round((n / top) * 100)),
  }))
}

export const nodeModeLabel = (mode: string): string => (DEFENSE_MODES as readonly string[]).includes(mode) ? MODE_LABEL[mode as DefenseMode] : mode || EMPTY_VALUE
