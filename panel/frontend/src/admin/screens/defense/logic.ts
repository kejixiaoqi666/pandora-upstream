import { formatCount, formatDateTime, relativeTime } from '../../../core/format'
import type { TagTone } from '../../../ui'
import {
  DEFENSE_MODES,
  type AttentionSeverity,
  type DefenseAttention,
  type DefenseGroup,
  type DefenseHour,
  type DefenseInbound,
  type DefenseIntel,
  type DefenseList,
  type DefenseMode,
  type DefenseServer,
  type DefenseSettings,
  type DefenseSource,
  type NetworkKind,
  type RiskBand,
  type RiskEvidence,
  type SourceClass,
  type SourceRisk,
} from './schemas'

// ---------------------------------------------------------------------------
// 开关
// ---------------------------------------------------------------------------
export const MODE_LABEL: Readonly<Record<DefenseMode, string>> = { off: '关闭', monitor: '仅观察', enforce: '强制执行' }

export const MODE_OPTIONS = DEFENSE_MODES.map((value) => ({ value, label: MODE_LABEL[value] }))

const RANK: Readonly<Record<DefenseMode, number>> = { off: 0, monitor: 1, enforce: 2 }

export type LevelKey = 'level2' | 'level3' | 'level4' | 'level5'

export interface LevelDef {
  key: LevelKey
  /** 节点上报里的级别名 */
  code: 'L2' | 'L3' | 'L4' | 'L5'
  name: string
  desc: string
  /** 这一级怎么被触发的补充说明（L4/L5 只执行面板下发的规则，节点自己不判） */
  note?: string
}

export const LEVELS: readonly LevelDef[] = [
  { key: 'level2', code: 'L2', name: 'L2 降级', desc: '给可疑来源的握手限速、拒绝回落转发；不断开连接，真用户偶发误伤也只是慢一点。' },
  { key: 'level3', code: 'L3', name: 'L3 拖延', desc: '把高分来源拖进慢速应答，耗掉扫描器的时间和连接；有每来源与全局上限。' },
  {
    key: 'level4',
    code: 'L4',
    name: 'L4 临时封禁',
    desc: '在连接入口丢弃来源，数分钟到数小时后自动解除。',
    note: '只执行「拦截规则」里的 L4 规则（决策引擎自动生成或手工添加）；开了内核层的节点还会在防火墙层丢包。',
  },
  {
    key: 'level5',
    code: 'L5',
    name: 'L5 长期封禁',
    desc: '确认的恶意来源封禁，最长 30 天，必须能被人工解除。',
    note: '只执行人工确认过的 L5 规则；决策引擎只会提议，不会自动生成。',
  },
]

export interface SettingsForm {
  mode: DefenseMode
  level2: DefenseMode
  level3: DefenseMode
  level4: DefenseMode
  level5: DefenseMode
}

export type DefenseForm = SettingsForm

export const formOf = (s: DefenseSettings): SettingsForm => ({ mode: s.mode, level2: s.level2, level3: s.level3, level4: s.level4, level5: s.level5 })

export const sameForm = (a: SettingsForm, b: SettingsForm): boolean =>
  a.mode === b.mode && a.level2 === b.level2 && a.level3 === b.level3 && a.level4 === b.level4 && a.level5 === b.level5

// ---------------------------------------------------------------------------
// 预设档位：把总开关加四级的 3^5 种组合收成四个常用档（用户 2026-11-02 定）；只是填表的快捷方式，接口与存储不变
// ---------------------------------------------------------------------------
export type PresetKey = 'monitor' | 'standard' | 'strict' | 'off'

export interface PresetDef {
  key: PresetKey
  label: string
  /** 一句话：这一档下节点会做什么 */
  summary: string
  form: SettingsForm
}

const allLevels = (mode: DefenseMode): SettingsForm => ({ mode, level2: mode, level3: mode, level4: mode, level5: mode })

export const PRESETS: readonly PresetDef[] = [
  { key: 'monitor', label: '观察', summary: '只记账，不动任何连接；“如果执行会怎样”的计数照常统计。', form: allLevels('monitor') },
  {
    key: 'standard',
    label: '标准（推荐）',
    summary: '自动给可疑来源降级限速、拖进慢速应答；封禁只记账，不真丢连接。',
    form: { mode: 'enforce', level2: 'enforce', level3: 'enforce', level4: 'monitor', level5: 'monitor' },
  },
  { key: 'strict', label: '严格', summary: '在标准的基础上，按「拦截规则」里的规则真正丢弃来源（含人工确认的长期封禁）。', form: allLevels('enforce') },
  { key: 'off', label: '关闭', summary: '应急用：节点只收集信息，不做任何处置。', form: allLevels('off') },
]

/** 当前表单正好等于哪个预设；都不等于返回 null（页面显示“自定义”） */
export const presetOf = (f: SettingsForm): PresetDef | null => PRESETS.find((p) => sameForm(p.form, f)) ?? null

/** 自定义时的一句话：每级实际生效的档（已按总开关取较低） */
export const effectiveLine = (f: SettingsForm): string => LEVELS.map((l) => `${l.code} ${MODE_LABEL[effectiveMode(f, l.key)]}`).join('，')

/** 备注与原因的长度上限（按字符计，Go 侧按 rune 数校验） */
export const NOTE_MAX = 200

export interface SettingsBody extends SettingsForm {
  note: string
}

export type BuiltSettings = { ok: true; body: SettingsBody } | { ok: false; errors: Record<string, string> }

/** PUT 整份替换：五项都带，原因选填（≤200 字，会进审计）；服务端同样校验 */
export function buildSettingsBody(f: SettingsForm, note: string): BuiltSettings {
  const errors: Record<string, string> = {}
  const trimmed = note.trim()
  if ([...trimmed].length > NOTE_MAX) errors.note = `原因最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  return { ok: true, body: { mode: f.mode, level2: f.level2, level3: f.level3, level4: f.level4, level5: f.level5, note: trimmed } }
}

const min = (a: DefenseMode, b: DefenseMode): DefenseMode => (RANK[a] <= RANK[b] ? a : b)

/** 总开关是各级的上限：总开关关闭则各级都不动作，总开关仅观察则各级最多观察 */
export const effectiveMode = (f: SettingsForm, level: LevelKey): DefenseMode => min(f.mode, f[level])

/** 把改动写成一句话列表，给确认框用 */
export function changeLines(from: SettingsForm, to: SettingsForm): string[] {
  const lines: string[] = []
  if (from.mode !== to.mode) lines.push(`总开关：${MODE_LABEL[from.mode]} → ${MODE_LABEL[to.mode]}`)
  for (const l of LEVELS) if (from[l.key] !== to[l.key]) lines.push(`${l.name}：${MODE_LABEL[from[l.key]]} → ${MODE_LABEL[to[l.key]]}`)
  return lines
}

/** 把「会让防御变弱」的改动挑出来：总开关或某级降档（enforce→monitor→off） */
export function weakens(from: SettingsForm, to: SettingsForm): boolean {
  if (RANK[to.mode] < RANK[from.mode]) return true
  return LEVELS.some((l) => RANK[to[l.key]] < RANK[from[l.key]])
}

// ---------------------------------------------------------------------------
// 节点同步状态：面板期望 vs 节点回报
// ---------------------------------------------------------------------------
export type SyncKind = 'synced' | 'pending' | 'capped' | 'unknown' | 'stale'

export interface SyncView {
  kind: SyncKind
  label: string
  tone: TagTone
  /** 悬停 / 展开时的补充说明 */
  detail: string
}

/** 节点空闲时每 5 分钟报一次，超过三倍间隔没报视为失联 */
export const STALE_MS = 15 * 60_000

export function parseEffective(raw: string): Partial<Record<LevelDef['code'], DefenseMode>> {
  const out: Partial<Record<LevelDef['code'], DefenseMode>> = {}
  for (const part of raw.split(',')) {
    const [k, v] = part.trim().split('=')
    const level = LEVELS.find((l) => l.code === k)
    if (level && (DEFENSE_MODES as readonly string[]).includes(v ?? '')) out[level.code] = v as DefenseMode
  }
  return out
}

/** 这台服务器实际该按哪一档运行：有权限组覆盖时用覆盖后的档位（desired_*），否则用全局开关 */
export function desiredFor(server: DefenseServer, global: DefenseSettings): { mode: DefenseMode; levels: DefenseForm; revision: number } {
  const mode = (DEFENSE_MODES as readonly string[]).includes(server.desired_mode) ? (server.desired_mode as DefenseMode) : global.mode
  const parsed = parseEffective(server.desired_levels)
  const levels: DefenseForm = {
    mode,
    level2: parsed.L2 ?? global.level2,
    level3: parsed.L3 ?? global.level3,
    level4: parsed.L4 ?? global.level4,
    level5: parsed.L5 ?? global.level5,
  }
  return { mode, levels, revision: global.revision }
}

export function serverSync(server: DefenseServer, desired: DefenseSettings, now: Date): SyncView {
  const age = now.getTime() - new Date(server.reported_at).getTime()
  if (age > STALE_MS) return { kind: 'stale', label: '失联', tone: 'warn', detail: '节点超过 15 分钟没有上报，显示的是它最后一次的状态。' }
  const want = desiredFor(server, desired)
  if (server.applied_revision === 0) {
    return { kind: 'unknown', label: '未应用', tone: 'neutral', detail: '节点还没有应用过面板下发的开关（节点版本较旧，或刚连上）；按它本地的 defense.json 运行。' }
  }
  if (server.applied_revision < want.revision) {
    return {
      kind: 'pending',
      label: '待应用',
      tone: 'info',
      detail: `面板这台的开关是第 ${want.revision} 版${server.pools > 0 ? `（含 ${server.pools} 个权限组覆盖）` : ''}，节点停在第 ${server.applied_revision} 版；它在线时会很快跟上。`,
    }
  }
  const eff = parseEffective(server.effective_levels)
  const form = want.levels
  const diff = LEVELS.filter((l) => eff[l.code] !== undefined && eff[l.code] !== effectiveMode(form, l.key))
  if (diff.length > 0) {
    return {
      kind: 'capped',
      label: '本地压低',
      tone: 'warn',
      detail: `节点本地配置限制了这几级：${diff.map((l) => `${l.name}（实际${MODE_LABEL[eff[l.code]!]}）`).join('、')}。本地总开关关闭永远优先于面板。`,
    }
  }
  return {
    kind: 'synced',
    label: '已同步',
    tone: 'ok',
    detail: `节点已应用第 ${server.applied_revision} 版开关${server.pools > 0 ? `（含 ${server.pools} 个权限组覆盖）` : ''}。`,
  }
}

// ---------------------------------------------------------------------------
// 内核层状态（节点上报的 kernel_fw 码，取值定义在 pdnd/kernel/defense_fw_run.go 的 FWState*）
// ---------------------------------------------------------------------------
export interface KernelFWView {
  label: string
  tone: TagTone
  detail: string
}

export function kernelFWView(server: Pick<DefenseServer, 'kernel_fw' | 'kernel_fw_scan_flags'>): KernelFWView {
  const flagged = server.kernel_fw_scan_flags > 0 ? `累计标记了 ${server.kernel_fw_scan_flags} 个端口扫描来源。` : '还没有标记过端口扫描来源。'
  switch (server.kernel_fw) {
    case 'ok':
      return { label: '运行中', tone: 'ok', detail: `规则已应用到内核，助手在正常出检测快照。${flagged}` }
    case 'idle':
      return { label: '待命', tone: 'neutral', detail: '节点打开了内核层，但 L4、L5 在这台节点上都是关闭，没有要下发的规则。' }
    case 'off':
      return { label: '未启用', tone: 'neutral', detail: '这台节点没有打开内核层（节点 defense.json 的 kernel_fw），只有进程内防御。安装命令加 --kernel-defense 可以启用。' }
    case 'truncated':
      return { label: '放行名单已满', tone: 'warn', detail: '认证成功的来源超过了内核层放行名单的上限，内核层这一轮只标记、不丢包（真用户不会被误伤）；进程内防御不受影响。' }
    case 'helper_error':
      return { label: '助手应用失败', tone: 'danger', detail: '内核层助手没能应用最新规则，内核里仍是上一份。到节点上看 journalctl -u pandora-native-defense。' }
    case 'no_helper':
      return { label: '助手未就绪', tone: 'danger', detail: '节点写不了规则文件：内核层助手没装，或规则目录不可写。重跑安装命令并加 --kernel-defense。' }
    case 'no_snapshot':
      return { label: '等待助手', tone: 'warn', detail: '助手还没有出过检测快照，或快照已过期（助手可能没在运行）。刚启用的话一分钟内会好。' }
    case '':
      return { label: '—', tone: 'neutral', detail: '这台节点没有上报内核层状态（节点版本较旧，或不是 Linux）。' }
    default:
      return { label: '未知', tone: 'neutral', detail: '节点报了面板不认识的内核层状态，可能是节点比面板新。' }
  }
}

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
  if (s === 'info') return 'info'
  return 'ok'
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
  if (level === 1) return 'info'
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

export const nodeModeLabel = (mode: string): string => (DEFENSE_MODES as readonly string[]).includes(mode) ? MODE_LABEL[mode as DefenseMode] : mode || '—'

// ---------------------------------------------------------------------------
// 来源归类（ASN 表 + ip2region）
// ---------------------------------------------------------------------------
export const KIND_LABEL: Readonly<Record<NetworkKind, string>> = {
  datacenter: '机房',
  scanner: '扫描器',
  tor: 'Tor 出口',
  education: '教育网',
  mobile: '移动网络',
  isp: '运营商',
  private: '内网',
  unknown: '未识别',
}

/** 只有机房和扫描器会被策略处置，所以只有它们醒目；其余一律中性 */
export function kindTone(kind: NetworkKind): TagTone {
  if (kind === 'scanner') return 'danger'
  if (kind === 'datacenter') return 'warn'
  return 'neutral'
}

const CONFIDENCE_LABEL: Readonly<Record<string, string>> = { high: '高', medium: '中', low: '低' }

/** 「机房 · 国内」这样的标签文字；未识别不写把握 */
export function kindText(c: SourceClass): string {
  const base = KIND_LABEL[c.kind]
  if (c.kind === 'unknown' || c.kind === 'private') return base
  return c.domestic ? `${base} · 国内` : base
}

export function confidenceText(c: SourceClass): string {
  return c.confidence === '' ? '' : `把握${CONFIDENCE_LABEL[c.confidence] ?? c.confidence}`
}

/** 「AS45102 ALIBABA-CN-NET · CN」；ASN 表里没有就写「无 ASN 记录」 */
export function asnLine(c: SourceClass): string {
  if (c.asn === 0) return '无 ASN 记录'
  const name = c.as_name.split(' ')[0] ?? ''
  return [`AS${c.asn}`, name, c.country].filter((p) => p !== '').join(' · ')
}

const LIST_EVIDENCE: Readonly<Record<string, string>> = { tor_exit: 'Tor 出口名单', aws: 'AWS 公布的地址段', gcp: 'Google Cloud 公布的地址段' }

const EVIDENCE_LABEL: ReadonlyArray<readonly [string, string]> = [
  ['asn_vendor:', '云厂商 AS 名：'],
  ['asn_name:', 'AS 名含：'],
  ['asn_word:', 'AS 名含通用词：'],
]

/** 把依据短码写成人话，悬停时给运维看「为什么这么判」 */
export function evidenceText(code: string): string {
  if (code.startsWith('list:')) return '名单命中：' + (LIST_EVIDENCE[code.slice(5)] ?? code.slice(5))
  if (code.startsWith('geo:')) return `ip2region 判为${KIND_LABEL[code.slice(4) as NetworkKind] ?? code.slice(4)}`
  for (const [prefix, label] of EVIDENCE_LABEL) if (code.startsWith(prefix)) return label + code.slice(prefix.length).replace('_', ' ')
  return code
}

export function classTitle(c: SourceClass): string {
  const why = c.evidence.map(evidenceText).join('；')
  return [asnLine(c), confidenceText(c), why].filter((p) => p !== '').join(' ｜ ')
}

// ---------------------------------------------------------------------------
// ASN 数据集状态
// ---------------------------------------------------------------------------
export interface IntelNote {
  /** warn = 需要人看一眼；neutral = 一切正常，只是告知 */
  tone: 'warn' | 'neutral'
  text: string
}

/** 开关「暂停下载外部 IP 情报」开着时，数据不更新是预期的：写「已暂停」，不当成过期或失败报 */
const FETCH_PAUSED_HINT = '要更新时到「安全 › 防御 › 设置」关掉「暂停下载外部 IP 情报」'

export function intelNote(intel: DefenseIntel | null, now: Date, fetchPaused = false): IntelNote | null {
  if (intel === null) return null
  const ago = (iso: string | null) => (iso === null ? '' : relativeTime(iso, now))
  if (fetchPaused && !intel.loaded) return { tone: 'neutral', text: `外部 IP 情报下载已暂停，还没有 ASN 数据，来源暂时无法归类。${FETCH_PAUSED_HINT}。` }
  if (!intel.loaded) {
    return {
      tone: 'warn',
      text: intel.last_error ? `还没有 ASN 数据，来源暂时无法归类。最近一次拉取失败：${intel.last_error}` : '还没有 ASN 数据，来源暂时无法归类；定时任务每小时拉取一次，第一次成功后这里会显示规模。',
    }
  }
  const size = `ASN 数据 IPv4 ${formatCount(intel.rows4)} 段 · IPv6 ${formatCount(intel.rows6)} 段 · ${formatCount(intel.asns)} 个 AS`
  if (intel.fell_back) return { tone: 'warn', text: `${size}。生效的数据集读不出来，已退回上一版，请检查数据库里的 ip_intel_datasets。` }
  if (fetchPaused) return { tone: 'neutral', text: `${size} · 已暂停更新，沿用 ${ago(intel.last_success_at ?? intel.fetched_at)}前下载的数据。${FETCH_PAUSED_HINT}。` }
  if (intel.failures > 0) {
    return { tone: 'warn', text: `${size}。最近 ${intel.failures} 次更新失败，仍在使用旧数据：${intel.last_error}` }
  }
  if (intel.stale) return { tone: 'warn', text: `${size}。已超过 48 小时没有成功更新（上次成功 ${ago(intel.last_success_at)}前）。` }
  return { tone: 'neutral', text: `${size} · 上次更新 ${ago(intel.last_success_at ?? intel.fetched_at)}前` }
}

// ---------------------------------------------------------------------------
// 前缀名单状态（Tor 出口、云厂商地址段）
// ---------------------------------------------------------------------------
export const LIST_LABEL: Readonly<Record<string, string>> = { list_tor_exit: 'Tor 出口', list_aws: 'AWS 地址段', list_gcp: 'Google Cloud 地址段' }

/** 前缀名单的一行状态：有名单出问题时只写问题（警示色），一切正常时写各名单规模与最旧的一次更新。
 * 外部 IP 情报下载暂停时，缺省名单（LIST_LABEL 里那三份）不更新、没数据都不算问题，只在末尾写「已暂停」；灰名单照常判 */
export function listsNote(lists: readonly DefenseList[], now: Date, fetchPaused = false): IntelNote | null {
  if (lists.length === 0) return null
  // 一天以内是「40 分钟」，更早是日期；只有前者要补「前」
  const ago = (iso: string | null) => {
    const r = iso === null ? '' : relativeTime(iso, now)
    return /\d-\d/.test(r) ? r : `${r}前`
  }
  const isPaused = (l: DefenseList) => fetchPaused && l.name in LIST_LABEL
  const problems: string[] = []
  for (const l of lists) {
    const label = LIST_LABEL[l.name] ?? l.name
    if (isPaused(l)) {
      if (l.loaded && l.fell_back) problems.push(`${label}：生效的数据读不出来，已退回上一版`)
      continue
    }
    if (!l.loaded) problems.push(l.last_error ? `${label}：还没有数据，最近拉取失败：${l.last_error}` : `${label}：还没有数据`)
    else if (l.fell_back) problems.push(`${label}：生效的数据读不出来，已退回上一版`)
    else if (l.failures > 0) problems.push(`${label}：最近 ${l.failures} 次更新失败，仍在使用旧数据：${l.last_error}`)
    else if (l.stale) problems.push(`${label}：已超过 72 小时没有成功更新（上次成功 ${ago(l.last_success_at)}）`)
  }
  if (problems.length > 0) return { tone: 'warn', text: `名单 ${problems.join('；')}` }
  const shown = lists.filter((l) => l.loaded || !isPaused(l))
  const sizes = shown.map((l) => `${LIST_LABEL[l.name] ?? l.name} ${formatCount(l.rows4 + l.rows6)} 段`).join(' · ')
  const oldest = shown.map((l) => l.last_success_at ?? l.fetched_at ?? '').sort()[0] ?? ''
  const paused = lists.some(isPaused) ? `Tor 出口与云厂商地址段已暂停更新。${FETCH_PAUSED_HINT}` : ''
  if (sizes === '') return { tone: 'neutral', text: `名单还没有数据：${paused}` }
  return { tone: 'neutral', text: `名单 ${sizes}${oldest ? ` · 最旧一份更新于 ${ago(oldest)}` : ''}${paused ? `。${paused}` : ''}` }
}

// ---------------------------------------------------------------------------
// 来源画像（评分 + 证据）
// ---------------------------------------------------------------------------
export const BAND_LABEL: Readonly<Record<RiskBand, string>> = { low: '低', watch: '留意', elevated: '偏高', high: '高', severe: '极高' }

export function riskTone(band: RiskBand): TagTone {
  if (band === 'severe' || band === 'high') return 'danger'
  if (band === 'elevated') return 'warn'
  return 'neutral'
}

export const riskText = (r: SourceRisk): string => `${r.score} · ${BAND_LABEL[r.band]}`

/** 证据一行：「+35 同一来源碰了本机多个端口」「−60 最近 30 天在节点上认证成功过」；0 分的只是说明，不带符号 */
export function evidenceLine(e: RiskEvidence): string {
  const sign = e.points > 0 ? `+${e.points}` : e.points < 0 ? `−${-e.points}` : '0'
  return `${sign} ${e.detail}`
}

/** 加分的在前（分高的在前），降分的在后，0 分说明最后 */
export function sortedEvidence(r: SourceRisk): RiskEvidence[] {
  const rank = (e: RiskEvidence) => (e.points > 0 ? 0 : e.points < 0 ? 1 : 2)
  return [...r.evidence].sort((a, b) => rank(a) - rank(b) || Math.abs(b.points) - Math.abs(a.points) || a.code.localeCompare(b.code))
}

// ---------------------------------------------------------------------------
// 权限组覆盖（DEF-701「按节点组开关」）
// ---------------------------------------------------------------------------
export interface GroupForm {
  pool_id: string
  form: SettingsForm
  note: string
}

export type BuiltGroup = { ok: true; body: Record<string, string> } | { ok: false; errors: Record<string, string> }

/** 写池覆盖：池与五档都要给，原因选填；服务端同口径校验 */
export function buildGroupBody(f: GroupForm): BuiltGroup {
  const errors: Record<string, string> = {}
  if (f.pool_id === '') errors.pool_id = '必填：选一个权限组'
  const note = f.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `原因最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  const { mode, level2, level3, level4, level5 } = f.form
  return { ok: true, body: { pool_id: f.pool_id, mode, level2, level3, level4, level5, note } }
}

/** 撤覆盖只带原因（选填） */
export function buildGroupDelete(note: string): { ok: true; body: { note: string } } | { ok: false; errors: Record<string, string> } {
  const t = note.trim()
  if ([...t].length > NOTE_MAX) return { ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } }
  return { ok: true, body: { note: t } }
}

/** 池覆盖相对全局的差异，一句话说清「这个池为什么不一样」 */
export function groupSummary(g: DefenseGroup, global: DefenseSettings): string {
  const parts: string[] = []
  if (g.mode !== global.mode) parts.push(`总开关 ${MODE_LABEL[global.mode]} → ${MODE_LABEL[g.mode]}`)
  for (const l of LEVELS) if (g[l.key] !== global[l.key]) parts.push(`${l.name} ${MODE_LABEL[global[l.key]]} → ${MODE_LABEL[g[l.key]]}`)
  return parts.length === 0 ? '与全局开关相同' : parts.join('；')
}
