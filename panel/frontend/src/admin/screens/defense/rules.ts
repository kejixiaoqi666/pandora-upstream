import type { TagTone } from '../../../ui'
import { formatCount } from '../../../core/format'
import { MODE_LABEL } from './logic'
import { STALE_MS } from './sync'
import type { DefenseMode, DefensePolicy, DefenseRule, GreyList, Greylist, RiskEvidence, RuleStatus, RulesBundle, RulesNode } from './schemas'

// ---------------------------------------------------------------------------
// 拦截规则与策略（对应 node/service/defense_rules*.go）
// ---------------------------------------------------------------------------
export const NOTE_MAX = 200

export const LEVEL_LABEL: Readonly<Record<4 | 5, string>> = { 4: 'L4 临时丢弃', 5: 'L5 长期封禁' }

/** 规则原因编号（与 service.RuleReason* 一致，只追加） */
const REASON_LABEL: Readonly<Record<number, string>> = { 1: '手工', 2: '画像评分', 3: '国内机房策略', 4: '重犯升级', 5: '公开扫描器名单', 6: 'CrowdSec 决定' }
export const reasonText = (reason: number): string => REASON_LABEL[reason] ?? `原因 ${reason}`

export const STATUS_LABEL: Readonly<Record<RuleStatus, string>> = { pending: '待确认', active: '生效中', revoked: '已撤销', expired: '已到期' }

export function statusTone(s: RuleStatus): TagTone {
  if (s === 'pending') return 'warn'
  return 'neutral'
}

export const originText = (r: DefenseRule): string => (r.origin === 'auto' ? '自动' : '手工')

const HOUR = 3600
const DAY = 24 * HOUR

/** 有效期选「永久」时的取值（只有 L5、只在手工新建时可选） */
export const TTL_PERMANENT = 'permanent'

/** 永久规则在库里的到期时刻是 9999-12-31（服务端 DefensePermanentExpiry）。只有到期时间、没有规则对象的读数（IP 情报、用户详情）靠它认永久 */
export const isPermanentUntil = (iso: string): boolean => new Date(iso).getUTCFullYear() >= 9999

/** 建规则时可选的有效期：L4 最长 24 小时，L5 最短 1 小时、最长 30 天，新建 L5 还可选永久（服务端同样校验） */
export function ttlOptions(level: 4 | 5, allowPermanent = false): ReadonlyArray<{ value: string; label: string }> {
  const opts =
    level === 4
      ? ([[600, '10 分钟'], [HOUR, '1 小时'], [6 * HOUR, '6 小时'], [DAY, '24 小时']] as const)
      : ([[DAY, '1 天'], [7 * DAY, '7 天'], [30 * DAY, '30 天']] as const)
  const out = opts.map(([s, label]) => ({ value: String(s), label }))
  return level === 5 && allowPermanent ? [...out, { value: TTL_PERMANENT, label: '永久' }] : out
}

export const defaultTTL = (level: 4 | 5): string => (level === 4 ? String(HOUR) : String(7 * DAY))

export function ttlText(seconds: number): string {
  if (seconds % DAY === 0) return `${seconds / DAY} 天`
  if (seconds % HOUR === 0) return `${seconds / HOUR} 小时`
  if (seconds % 60 === 0) return `${seconds / 60} 分钟`
  return `${seconds} 秒`
}

/** 到期那一列：待确认的是“提议”的有效期，生效的是规则到期时间 */
export function ruleExpiryText(r: DefenseRule, format: (iso: string) => string): string {
  switch (r.status) {
    case 'pending':
      return `提议有效至 ${format(r.expires_at)}`
    case 'active':
      return r.permanent ? '永久' : `${format(r.expires_at)} 到期`
    case 'revoked':
      return r.revoked_at ? `${format(r.revoked_at)} 撤销` : '已撤销'
    default:
      return `${format(r.expires_at)} 已到期`
  }
}

/** 证据的一行：自动规则带「评分」与分数最高的几项；手工规则没有 */
export function evidenceBrief(r: DefenseRule, max = 3): string {
  const items = r.evidence.filter((e: RiskEvidence) => e.code !== 'score').slice(0, max)
  const score = r.evidence.find((e) => e.code === 'score')
  const head = score ? `评分 ${score.points}` : ''
  const rest = items.map((e) => e.detail).filter((d) => d !== '')
  return [head, ...rest].filter((p) => p !== '').join('；')
}

export interface RuleForm {
  prefix: string
  level: 4 | 5
  /** ttlOptions 的 value：秒 */
  ttl: string
  note: string
}

export const emptyRuleForm: RuleForm = { prefix: '', level: 4, ttl: defaultTTL(4), note: '' }

export interface RuleBody {
  prefix: string
  level: 4 | 5
  ttl_seconds: number
  /** 永久（只有 L5）：为 true 时服务端忽略 ttl_seconds */
  permanent?: boolean
  note: string
}

export type BuiltRule = { ok: true; body: RuleBody } | { ok: false; errors: Record<string, string> }

/** 前端只挡空前缀与超长原因；地址是否合法、是否太宽、是否与豁免重叠以服务端为准。
 *  原因选填（11-10 起），写了进审计。 */
export function buildRuleBody(form: RuleForm): BuiltRule {
  const errors: Record<string, string> = {}
  const prefix = form.prefix.trim()
  if (prefix === '') errors.prefix = '必填：来源地址或网段（如 203.0.113.9 或 203.0.113.0/24）'
  const note = form.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `备注最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  if (form.level === 5 && form.ttl === TTL_PERMANENT) return { ok: true, body: { prefix, level: 5, ttl_seconds: 0, permanent: true, note } }
  return { ok: true, body: { prefix, level: form.level, ttl_seconds: Number(form.ttl), note } }
}

// ---------------------------------------------------------------------------
// 确认 / 驳回 / 撤销的原因选填（11-10 起），写了进审计
// ---------------------------------------------------------------------------
export type BuiltNote = { ok: true; note: string } | { ok: false; error: string }

/** 规整一次性写操作的原因：去空白、最多 200 字 */
export function buildWriteReason(note: string): BuiltNote {
  const trimmed = note.trim()
  if ([...trimmed].length > NOTE_MAX) return { ok: false, error: `原因最多 ${NOTE_MAX} 字` }
  return { ok: true, note: trimmed }
}

// ---------------------------------------------------------------------------
// 国内机房策略
// ---------------------------------------------------------------------------
export const POLICY_MODES: ReadonlyArray<{ value: DefenseMode; label: string }> = (['off', 'monitor', 'enforce'] as const).map((value) => ({ value, label: MODE_LABEL[value] }))

export interface PolicyForm {
  mode: DefenseMode
  note: string
  /** 风险等级 2 及以上切到强制执行时勾选「我知道风险」 */
  ack?: boolean
  /** 危险等级要手输的确认语 */
  confirm?: string
}

/** 危险等级下要手输的确认语（同 Go 的 RiskDangerConfirmText） */
export const RISK_CONFIRM_TEXT = '确认开启'

/** 请求体里的 key 缺省是国内机房策略；灰名单策略要显式写 greylist；国内机房切到强制执行时带风险确认 */
export interface PolicyBody {
  key?: 'greylist'
  mode: DefenseMode
  note: string
  ack_level?: number
  confirm_text?: string
}

export type BuiltPolicy = { ok: true; body: PolicyBody } | { ok: false; errors: Record<string, string> }

/**
 * risk 是国内机房策略的风险等级（1–4，同 Go service/defense_risk.go）；只在国内机房策略切到强制执行时用：
 * 2 级起要勾「我知道风险」，3 级起要写原因，4 级还要输入「确认开启」。服务端会按现算的等级再核一遍。
 */
export function buildPolicyBody(form: PolicyForm, current: Pick<DefensePolicy, 'mode'>, key?: 'greylist', risk?: number): BuiltPolicy {
  const errors: Record<string, string> = {}
  const note = form.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `原因最多 ${NOTE_MAX} 字`
  if (form.mode === current.mode) errors.mode = '和当前模式一样，不需要改'
  const gated = !key && form.mode === 'enforce' && risk !== undefined && risk > 1
  if (gated) {
    if (!form.ack) errors.ack = '请先确认已了解风险'
    if (risk >= 3 && note === '') errors.note = '风险等级为警告及以上，必须写开启原因'
    if (risk >= 4 && (form.confirm ?? '').trim() !== RISK_CONFIRM_TEXT) errors.confirm_text = `请输入「${RISK_CONFIRM_TEXT}」`
  }
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  if (key) return { ok: true, body: { key, mode: form.mode, note } }
  if (gated) return { ok: true, body: { mode: form.mode, note, ack_level: risk, confirm_text: risk >= 4 ? (form.confirm ?? '').trim() : '' } }
  return { ok: true, body: { mode: form.mode, note } }
}

/** 策略卡片上的一句话 */
export function policySummary(p: DefensePolicy, b: RulesBundle | null): string {
  if (p.mode === 'off') return '已关闭：不会向节点下发国内机房前缀。'
  if (!p.intel_loaded) return 'ASN 数据还没加载，暂时展开不出前缀。'
  const n = b ? b.policy : 0
  if (p.mode === 'monitor') return `仅观察：${n} 条前缀已下发给节点，命中只记账（“本来会丢”），不丢连接。`
  return `强制执行：${n} 条前缀已下发给节点；节点上 L4 档位为“强制执行”时，命中的连接会被直接关闭。`
}

// ---------------------------------------------------------------------------
// 外部情报灰名单（node/service/defense_greylist.go）：只把未认证来源降到 L2 / L3，从不丢弃连接
// ---------------------------------------------------------------------------
export const greyListLabel = (name: string): string => name.replace(/^grey_/, '')

/** 策略卡片上的一句话 */
export function greylistSummary(g: Greylist): string {
  if (g.mode === 'off') return '已关闭：规则包里没有灰名单，旧版节点也不会收到它们不认识的规则。'
  if (g.lists.length === 0 && !g.crowdsec.configured) return '没有配置任何来源（配置文件 defense.greylist.*），开着也不会下发规则。'
  if (g.mode === 'monitor') return `仅观察：${formatCount(g.rules)} 条灰名单已下发给节点，节点只统计“本来会降级”，不改变任何连接。`
  return `强制执行：${formatCount(g.rules)} 条灰名单已下发；命中的未认证来源最多被降到 L2 / L3（限制握手并发、拖延），不会被丢弃，认证成功过的来源不受影响。`
}



export interface Health {
  label: string
  tone: TagTone
  detail: string
}

export function greyListHealth(l: GreyList): Health {
  if (!l.loaded) return { label: '无数据', tone: 'warn', detail: l.last_error || '还没有成功拉取过这份名单。' }
  if (l.fell_back) return { label: '已回滚', tone: 'warn', detail: '最新一版数据读不出来，正在用上一版。' }
  if (l.failures > 0) return { label: `拉取失败 ${l.failures} 次`, tone: 'warn', detail: l.last_error || '最近一次拉取失败，沿用上一版数据。' }
  if (l.stale) return { label: '数据过期', tone: 'warn', detail: '很久没有成功拉取了，沿用旧数据。' }
  return { label: '正常', tone: 'neutral', detail: '最近一次拉取成功。' }
}

/** CrowdSec 每分钟同步一次；超过这么久没成功就算过期 */
export const CROWDSEC_STALE_MS = 10 * 60_000

export function crowdsecHealth(c: Greylist['crowdsec'], now: Date): Health {
  if (!c.configured) return { label: '未配置', tone: 'neutral', detail: '配置文件里没有 defense.greylist.crowdsec；只用公开名单。' }
  if (c.last_error) return { label: '同步失败', tone: 'warn', detail: `${c.last_error}。已有的决定继续生效，到期自然回落。` }
  if (!c.synced_at) return { label: '等待同步', tone: 'neutral', detail: '还没有成功同步过。' }
  if (now.getTime() - new Date(c.synced_at).getTime() > CROWDSEC_STALE_MS) return { label: '同步过期', tone: 'warn', detail: '超过 10 分钟没有成功同步。' }
  return { label: '正常', tone: 'neutral', detail: '最近一次同步成功。' }
}

/** 节点列：真的抬了分数的次数 / 仅观察时本来会降级的次数 */
export const greyCountText = (n: Pick<RulesNode, 'grey_applied' | 'would_grey'>): string => `${formatCount(n.grey_applied)} / ${formatCount(n.would_grey)}`

// ---------------------------------------------------------------------------
// 节点同步
// ---------------------------------------------------------------------------
export type RulesSyncKind = 'synced' | 'behind' | 'none' | 'stale' | 'idle'

export interface RulesSync {
  kind: RulesSyncKind
  label: string
  tone: TagTone
  detail: string
}

export function nodeRulesSync(n: RulesNode, bundle: RulesBundle | null, now: Date): RulesSync {
  const age = now.getTime() - new Date(n.reported_at).getTime()
  if (age > STALE_MS) return { kind: 'stale', label: '失联', tone: 'warn', detail: '节点超过 15 分钟没有上报，显示的是它最后一次的状态。' }
  if (bundle === null) return { kind: 'idle', label: '无规则', tone: 'neutral', detail: '面板还没有签发过规则包。' }
  if (n.rules_seq === 0) {
    return { kind: 'none', label: '未收到', tone: 'neutral', detail: '节点还没有应用过规则包（版本较旧、没协商 defense_v1，或刚连上）。' }
  }
  if (n.rules_seq < bundle.seq) {
    return { kind: 'behind', label: '待应用', tone: 'neutral', detail: `面板规则包是第 ${bundle.seq} 版，节点停在第 ${n.rules_seq} 版；它在线时会很快跟上。` }
  }
  return { kind: 'synced', label: '已同步', tone: 'neutral', detail: `节点已应用第 ${n.rules_seq} 版规则包。` }
}

/** 节点拒收过规则包（验签、断路器、格式）时给运维一个提醒 */
export const rejectedNote = (n: RulesNode): string =>
  n.rules_rejected === 0 ? '' : n.breaker_trips > 0 ? `拒收 ${n.rules_rejected} 次（断路器触发 ${n.breaker_trips} 次：规则会命中太多认证成功的来源）` : `拒收 ${n.rules_rejected} 次`
