import { EMPTY_VALUE, formatCount, formatDateTime, formatPercent } from '../../../core/format'
import type { GuardBucket, GuardMode, GuardRule, GuardSettings, RuleAction, RuleKind, RuleScope, ScopeStats } from './schemas'
import { NETWORK_KIND_LABEL } from '../../network-kind'

export const MODE_LABEL: Record<GuardMode, string> = { monitor: '只记录，不拦', enforce: '开始拦截' }

export const KIND_LABEL: Record<RuleKind, string> = { ip: 'IP 或网段', ua: '客户端标识（UA）', token: '订阅令牌' }
export const ACTION_LABEL: Record<RuleAction, string> = { deny: '拦截', allow: '放行' }
export const SCOPE_LABEL: Record<RuleScope, string> = { subscription: '订阅', site: '网站', all: '订阅与网站' }

export const REASON_LABEL: Record<string, string> = {
  ip_deny: 'IP 在拦截名单里',
  ua_deny: '客户端标识在拦截名单里',
  link_preview: '聊天软件的链接预览抓取订阅',
  empty_ua: '拉订阅没带客户端标识',
  script_ua: '脚本或命令行拉订阅（只记录）',
  token_deny: '令牌在拦截名单里',
  rate_ip: '同一来源 IP 拉得太频繁',
  datacenter_ip: '来源是机房或云厂商',
  scanner_ip: '来源是公开的扫描器',
  score_observe: '风险分到了观察线',
  score_honeypot: '风险分到了蜜罐线',
  score_block: '风险分到了拦截线',
  token_enum: '反复试不存在的订阅链接（猜链接）',
  daily_quota: '超过每日拉取次数',
  auto_ban: '来源已被自动临时封禁',
  ipv6_rejected: '用户用 IPv6 网络登录或使用面板，被拒绝',
}
export const reasonLabel = (r: string): string => REASON_LABEL[r] ?? r

export const VERDICT_LABEL = {
  would_block: '本应拦',
  blocked: '已拦',
  observe: '观察',
  would_honeypot: '本应给假订阅',
  honeypot: '给了假订阅',
  challenged: '要求先验证',
} as const

export const VERDICT_TONE = { would_block: 'warn', blocked: 'danger', observe: 'neutral', would_honeypot: 'warn', honeypot: 'danger', challenged: 'warn' } as const

/** 名单值怎么显示：令牌只给哈希的前 12 位（名单里存的本来就是哈希，不是令牌） */
export function ruleValueText(r: Pick<GuardRule, 'kind' | 'value'>): string {
  return r.kind === 'token' ? `${r.value.slice(0, 12)}…` : r.value
}

/** 命中规则、已处置或本该处置的请求数（观察只记录，不算命中） */
export function hitCount(t: ScopeStats['totals']): number {
  return t.would_block + t.blocked + t.would_honeypot + t.honeypot + t.challenged
}

export interface Rates {
  total: number
  /** 命中的占比，0–1 */
  hitRatio: number
}

export function rates(s: ScopeStats): Rates {
  const hit = hitCount(s.totals)
  const total = s.totals.pass + hit + s.totals.observe
  return { total, hitRatio: total === 0 ? 0 : hit / total }
}

export function rateText(r: Rates): string {
  return r.total === 0 ? EMPTY_VALUE : formatPercent(r.hitRatio)
}

export interface Bar {
  hour: string
  total: number
  hit: number
  /** 柱高占最高柱的百分比，有数据时至少 4% */
  pct: number
  /** 命中部分占这根柱的百分比 */
  hitPct: number
}

/** 趋势柱：每小时一根；最高的那根当 100% */
export function trendBars(s: ScopeStats): Bar[] {
  const rows = s.trend.map((p) => {
    const hit = p.would_block + p.blocked + p.would_honeypot + p.honeypot + p.challenged
    return { hour: p.hour, total: p.pass + p.observe + hit, hit }
  })
  const top = rows.reduce((m, r) => Math.max(m, r.total), 0)
  return rows.map((r) => ({
    ...r,
    pct: top === 0 || r.total === 0 ? 0 : Math.max(4, Math.round((r.total / top) * 100)),
    hitPct: r.total === 0 ? 0 : Math.round((r.hit / r.total) * 100),
  }))
}

/** 命中原因按次数从多到少 */
export function reasonRows(s: ScopeStats): Array<{ reason: string; label: string; n: number }> {
  return Object.entries(s.reasons)
    .map(([reason, n]) => ({ reason, label: reasonLabel(reason), n }))
    .sort((a, b) => b.n - a.n || a.reason.localeCompare(b.reason))
}

export function countText(n: number): string {
  return formatCount(n)
}

/** 模式横幅：监控模式要一句话讲清「现在不拦、只记」 */
export function modeBanner(mode: GuardMode, wouldAct: number, scope: 'subscription' | 'site'): { tone: 'warn' | 'ok'; title: string; body: string } {
  const where = scope === 'subscription' ? '订阅' : '网站入口'
  if (mode === 'enforce') {
    return {
      tone: 'ok',
      title: `${where}防御已开启拦截`,
      body: scope === 'subscription' ? '命中的请求收到「不存在」页面' : '命中的请求收到「操作太频繁」',
    }
  }
  return {
    tone: 'warn',
    title: '现在只记录，不拦截',
    body:
      wouldAct > 0
        ? `${formatCount(wouldAct)} 次${where}请求本该被处置，确认没误伤再切到拦截`
        : `还没有${where}请求命中规则`,
  }
}

export interface AddForm {
  kind: RuleKind
  action: RuleAction
  scope: RuleScope
  values: string
  note: string
  /** 修改原因，选填，写进审计 */
  reason: string
  /** 有效期（分钟），'0' = 永久；取值见 EXPIRY_OPTIONS */
  expires: string
}

/** 添加名单的有效期选项（分钟） */
export const EXPIRY_OPTIONS = [
  { value: '0', label: '永久' },
  { value: '60', label: '1 小时' },
  { value: '1440', label: '1 天' },
  { value: '10080', label: '7 天' },
  { value: '43200', label: '30 天' },
]

/** 名单的有效期显示：永久、已过期（等每小时清理时删掉）、到期时刻 */
export function ruleExpiryText(r: Pick<GuardRule, 'expires_at'>, now: Date): string {
  if (!r.expires_at) return '永久'
  return new Date(r.expires_at).getTime() <= now.getTime() ? '已过期' : `${formatDateTime(r.expires_at)} 到期`
}

export function emptyAddForm(): AddForm {
  return { kind: 'ip', action: 'deny', scope: 'subscription', values: '', note: '', reason: '', expires: '0' }
}

export const MAX_VALUES = 1000

/** 多行输入拆成值：按换行、逗号、空白分隔，去空行 */
export function splitValues(raw: string): string[] {
  return raw
    .split(/[\n,，;；]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

/** 修改原因：选填、最多 200 个字（与后端同口径，11-10 起不再必填）；没问题返回 undefined */
export function reasonProblem(reason: string): string | undefined {
  if ([...reason.trim()].length > 200) return '原因最多 200 个字'
  return undefined
}

export function addProblems(f: AddForm): Record<string, string> {
  const out: Record<string, string> = {}
  const n = splitValues(f.values).length
  if (n === 0) out.values = '至少填一条'
  else if (n > MAX_VALUES) out.values = `一次最多 ${MAX_VALUES} 条`
  if ([...f.note.trim()].length > 200) out.note = '备注最多 200 个字'
  const r = reasonProblem(f.reason)
  if (r) out.reason = r
  return out
}

export function addBody(f: AddForm) {
  return { kind: f.kind, action: f.action, scope: f.scope, values: splitValues(f.values), note: f.note.trim(), reason: f.reason.trim(), expires_minutes: Number(f.expires) }
}

export function addResultText(r: { added: number; existing: number; invalid: readonly string[] }): { text: string; tone: 'ok' | 'danger' } {
  const parts = [`新增 ${r.added} 条`]
  if (r.existing > 0) parts.push(`已存在 ${r.existing} 条`)
  if (r.invalid.length > 0) parts.push(`${r.invalid.length} 条看不懂（${r.invalid.slice(0, 2).join('、')}${r.invalid.length > 2 ? '…' : ''}）`)
  return { text: parts.join('，'), tone: r.invalid.length > 0 ? 'danger' : 'ok' }
}

// ---------------------------------------------------------------------------
// 防御设置表单：数字一律用字符串编辑，校验后再转整数
// ---------------------------------------------------------------------------
export interface SettingsForm {
  mode: GuardMode
  subPerMinute: string
  blockDatacenter: boolean
  blockScanner: boolean
  scoreObserve: string
  scoreHoneypot: string
  scoreBlock: string
  sitePerMinute: string
  siteBlockDatacenter: boolean
  siteBlockScanner: boolean
  siteChallenge: boolean
  siteRequireIpv4: boolean
  subEnumLimit: string
  subWatermark: boolean
  insiderGroupSNI: boolean
  alertHits: string
  alertLeakIPs: string
  dailyPullLimit: string
  autoBan: boolean
  blockReport: boolean
  autoBanHits: string
  autoBanMinutes: string
  couseDisconnect: boolean
  couseDisconnectMinutes: string
}

export function settingsToForm(s: GuardSettings): SettingsForm {
  return {
    mode: s.mode,
    subPerMinute: String(s.sub_ip_per_minute),
    blockDatacenter: s.block_datacenter,
    blockScanner: s.block_scanner,
    scoreObserve: String(s.score_observe),
    scoreHoneypot: String(s.score_honeypot),
    scoreBlock: String(s.score_block),
    sitePerMinute: String(s.site_ip_per_minute),
    siteBlockDatacenter: s.site_block_datacenter,
    siteBlockScanner: s.site_block_scanner,
    siteChallenge: s.site_challenge,
    siteRequireIpv4: s.site_require_ipv4,
    subEnumLimit: String(s.sub_enum_limit),
    subWatermark: s.sub_watermark,
    insiderGroupSNI: s.insider_group_sni,
    alertHits: String(s.alert_hits_per_hour),
    alertLeakIPs: String(s.alert_leak_ips),
    dailyPullLimit: String(s.sub_daily_pull_limit),
    autoBan: s.auto_ban,
    blockReport: s.block_report,
    autoBanHits: String(s.auto_ban_hits),
    autoBanMinutes: String(s.auto_ban_minutes),
    couseDisconnect: s.couse_disconnect,
    couseDisconnectMinutes: String(s.couse_disconnect_minutes),
  }
}

const int = (v: string): number | null => {
  const t = v.trim()
  return /^\d+$/.test(t) ? Number(t) : null
}

export function settingsProblems(f: SettingsForm): Record<string, string> {
  const out: Record<string, string> = {}
  const range = (key: string, v: string, max: number, hint: string) => {
    const n = int(v)
    if (n === null || n > max) out[key] = hint
    return n
  }
  range('sub_ip_per_minute', f.subPerMinute, 100000, '填 0 到 100000 的整数，0 表示不额外限制')
  range('site_ip_per_minute', f.sitePerMinute, 100000, '填 0 到 100000 的整数，0 表示不额外限制')
  const obs = range('score_observe', f.scoreObserve, 1000, '填 0 到 1000，0 表示不启用这一档')
  const hp = range('score_honeypot', f.scoreHoneypot, 1000, '填 0 到 1000，0 表示不启用这一档')
  const blk = range('score_block', f.scoreBlock, 1000, '填 0 到 1000，0 表示不启用这一档')
  range('alert_hits_per_hour', f.alertHits, 10_000_000, '填 0 到 10000000，0 表示不告警')
  range('alert_leak_ips', f.alertLeakIPs, 1000, '填 0 到 1000，0 表示不告警')
  range('sub_enum_limit', f.subEnumLimit, 200, '填 0 到 200 的整数，0 表示不启用')
  range('sub_daily_pull_limit', f.dailyPullLimit, 100000, '填 0 到 100000，0 表示不限')
  const hits = range('auto_ban_hits', f.autoBanHits, 10000, '填 5 到 10000')
  if (hits !== null && hits < 5) out.auto_ban_hits = '填 5 到 10000'
  const mins = range('auto_ban_minutes', f.autoBanMinutes, 43200, '填 5 到 43200 分钟（30 天）')
  if (mins !== null && mins < 5) out.auto_ban_minutes = '填 5 到 43200 分钟（30 天）'
  const couseMins = range('couse_disconnect_minutes', f.couseDisconnectMinutes, 60, '填 1 到 60 分钟')
  if (couseMins !== null && couseMins < 1) out.couse_disconnect_minutes = '填 1 到 60 分钟'
  if (obs !== null && hp !== null && blk !== null && Object.keys(out).length === 0) {
    if (obs > 0 && hp > 0 && obs > hp) out.score_honeypot = '观察线不能高于蜜罐线'
    else if (hp > 0 && blk > 0 && hp > blk) out.score_block = '蜜罐线不能高于拦截线'
    else if (obs > 0 && blk > 0 && obs > blk) out.score_block = '观察线不能高于拦截线'
  }
  return out
}

export function settingsBody(f: SettingsForm, reason: string) {
  return {
    mode: f.mode,
    sub_ip_per_minute: Number(f.subPerMinute),
    block_datacenter: f.blockDatacenter,
    block_scanner: f.blockScanner,
    score_observe: Number(f.scoreObserve),
    score_honeypot: Number(f.scoreHoneypot),
    score_block: Number(f.scoreBlock),
    site_ip_per_minute: Number(f.sitePerMinute),
    site_block_datacenter: f.siteBlockDatacenter,
    site_block_scanner: f.siteBlockScanner,
    site_challenge: f.siteChallenge,
    site_require_ipv4: f.siteRequireIpv4,
    sub_enum_limit: Number(f.subEnumLimit),
    sub_watermark: f.subWatermark,
    insider_group_sni: f.insiderGroupSNI,
    alert_hits_per_hour: Number(f.alertHits),
    alert_leak_ips: Number(f.alertLeakIPs),
    sub_daily_pull_limit: Number(f.dailyPullLimit),
    auto_ban: f.autoBan,
    block_report: f.blockReport,
    auto_ban_hits: Number(f.autoBanHits),
    auto_ban_minutes: Number(f.autoBanMinutes),
    couse_disconnect: f.couseDisconnect,
    couse_disconnect_minutes: Number(f.couseDisconnectMinutes),
    reason: reason.trim(),
  }
}

/** 表单与已保存的设置是否有差别（保存按钮是否可点） */
/** 防御设置里折叠的「高级」组的校验字段名（与后端 DTO 同键） */
const ADVANCED_ERROR_KEYS = ['score_observe', 'score_honeypot', 'score_block', 'alert_hits_per_hour', 'alert_leak_ips']

/** 折叠的高级组里已经配了东西（评分线、告警线非 0，或开了只接受 IPv4）：默认展开，免得生效的设置藏起来 */
export function advancedConfigured(f: SettingsForm): boolean {
  return [f.scoreObserve, f.scoreHoneypot, f.scoreBlock, f.alertHits, f.alertLeakIPs].some((v) => Number(v) > 0) || f.siteRequireIpv4
}

/** 高级组里有字段校验没过：强制展开，免得错误藏在折叠里 */
export function advancedHasError(errors: Record<string, string>): boolean {
  return ADVANCED_ERROR_KEYS.some((k) => errors[k] !== undefined)
}

/** 改了几处，给保存条计数 */
export function settingsChanges(f: SettingsForm, saved: GuardSettings): number {
  const base = settingsToForm(saved)
  return (Object.keys(base) as Array<keyof SettingsForm>).filter((k) => f[k] !== base[k]).length
}

// ---------------------------------------------------------------------------
// IP 归属分析
// ---------------------------------------------------------------------------
export const REGION_LABEL: Record<string, string> = { domestic: '中国大陆', overseas: '境外', private: '内网', unknown: '未识别' }

export function kindLabel(key: string): string {
  return NETWORK_KIND_LABEL[key] ?? key
}

export interface ShareRow {
  key: string
  label: string
  ips: number
  fetches: number
  /** 占拉取总次数的比例，0–1 */
  ratio: number
}

/** 汇总行：按拉取次数占比，标签优先用传入的映射，其次桶自带的名字 */
export function shareRows(buckets: readonly GuardBucket[], total: number, labels: Record<string, string> = {}): ShareRow[] {
  return buckets.map((b) => ({
    key: b.key,
    label: labels[b.key] ?? (b.name ? `${b.name}${/^\d+$/.test(b.key) ? `（AS${b.key}）` : ''}` : b.key),
    ips: b.ips,
    fetches: b.fetches,
    ratio: total === 0 ? 0 : b.fetches / total,
  }))
}
