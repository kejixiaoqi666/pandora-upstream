import { ApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { formatRelativeTime } from '../../../core/format'

// ---------------------------------------------------------------------------
// 设备名：用户端会话都是网页登录，UA 多为浏览器；认不出的给「未知设备」
// ---------------------------------------------------------------------------
const CLIENTS: ReadonlyArray<readonly [RegExp, string]> = [
  [/Shadowrocket/i, 'Shadowrocket'],
  [/Hiddify/i, 'Hiddify'],
  [/clash-verge|Clash Verge/i, 'Clash Verge'],
  [/sing-box|SFA|SFI|SFM/, 'sing-box'],
  [/Stash/i, 'Stash'],
  [/v2rayN/i, 'v2rayN'],
  [/Edg(e|A|iOS)?\//, 'Edge'],
  [/OPR\/|Opera/, 'Opera'],
  [/Firefox\/|FxiOS\//, 'Firefox'],
  [/Chrome\/|CriOS\//, 'Chrome'],
  [/Safari\//, 'Safari'],
]

const SYSTEMS: ReadonlyArray<readonly [RegExp, string]> = [
  [/iPad/, 'iPad'],
  [/iPhone|iOS/, 'iPhone'],
  [/HarmonyOS|OpenHarmony/, 'HarmonyOS'],
  [/Android/, 'Android'],
  [/Windows/, 'Windows'],
  [/Mac OS X|Macintosh|macOS/, 'macOS'],
  [/CrOS/, 'ChromeOS'],
  [/Linux/, 'Linux'],
]

/** 设备图标：手机类系统用手机，其余（含认不出的）用电脑 */
export function deviceKind(ua: string): 'phone' | 'desk' {
  return /iPhone|iPad|iOS|Android|HarmonyOS|OpenHarmony/.test(ua) ? 'phone' : 'desk'
}

export function deviceName(ua: string): string {
  const client = CLIENTS.find(([re]) => re.test(ua))?.[1]
  const system = SYSTEMS.find(([re]) => re.test(ua))?.[1]
  if (client && system) return `${client} · ${system}`
  return client ?? system ?? '未知设备'
}

/** 会话的「最近活跃」：刚刚活跃 / 3 分钟前活跃 / 昨天 14:05 活跃 / 2026-11-30 活跃（R114）；以数字结尾的和「活跃」之间空一格 */
export function lastSeenLabel(at: string, now: Date = new Date()): string {
  const rel = formatRelativeTime(at, now)
  return /\d$/.test(rel) ? `${rel} 活跃` : `${rel}活跃`
}

/** 登录时间「MM-DD HH:mm」（样稿 `登录于 10-16 09:12`），按浏览器本地时区 */
export function loginAtLabel(at: string): string {
  const d = new Date(at)
  if (Number.isNaN(d.getTime())) return at
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

/**
 * 其他设备按设备名合并（真站一个账号几十条会话，多数是同一台反复登录或认不出的「未知设备」）：
 * 组内按最近活跃倒序，组按组里最近的一次活跃倒序；图标按组里第一条（同名设备系统相同）
 */
export function groupDevices<T extends { user_agent: string; last_seen_at: string }>(others: readonly T[]): { name: string; kind: 'phone' | 'desk'; sessions: T[] }[] {
  const groups = new Map<string, T[]>()
  for (const s of [...others].sort((a, b) => b.last_seen_at.localeCompare(a.last_seen_at))) {
    const name = deviceName(s.user_agent)
    const list = groups.get(name)
    if (list) list.push(s)
    else groups.set(name, [s])
  }
  // Map 按插入顺序，插入时已是按最近活跃倒序
  return [...groups].map(([name, sessions]) => ({ name, kind: deviceKind(sessions[0]!.user_agent), sessions }))
}

// ---------------------------------------------------------------------------
// 改密码（契约用户端-10 POST v1/me/password）
// ---------------------------------------------------------------------------

export interface PasswordErrors {
  old?: string
  next?: string
  /** 落不到字段上的（断网、5xx 等） */
  form?: string
}

/**
 * 错误落位：401 是「当前密码不正确」（不是会话失效，api 的 passwordCheck 已拦下登出）；
 * 400 是新旧相同；422 的 fields 键名是 old_password / new_password（任一为空时两个都回）与 password（新密码规则）。
 */
export function passwordErrors(error: unknown): PasswordErrors {
  if (!(error instanceof ApiError)) return { form: '修改失败，请稍后重试' }
  if (error.status === 401) return { old: error.message || '当前密码不正确' }
  if (error.status === 400) return { next: error.message }
  const f = error.fields
  if (f.old_password || f.new_password || f.password) {
    return { ...(f.old_password ? { old: f.old_password } : {}), ...(f.password || f.new_password ? { next: f.password ?? f.new_password } : {}) }
  }
  // 落不到字段上的（断网、5xx 等）：服务端原话，5xx 带排障编号
  return { form: failureText(error, '修改失败，请稍后重试') }
}

// ---------------------------------------------------------------------------
// 通知偏好：后端固定 5 项（3 类 × 2 渠道，营销类只发邮件）；同一类里的到期、流量、工单回复只能一起开关
// ---------------------------------------------------------------------------
export const PREF_CATEGORIES = ['transactional', 'service', 'marketing'] as const
export const PREF_CHANNELS = ['email', 'telegram'] as const
export type PrefCategory = (typeof PREF_CATEGORIES)[number]
export type PrefChannel = (typeof PREF_CHANNELS)[number]

export const PREF_ROWS: ReadonlyArray<{
  category: PrefCategory
  label: string
  hint: string
  channels: ReadonlyArray<PrefChannel>
}> = [
  { category: 'transactional', label: '交易通知', hint: '支付成功等，不能关', channels: ['email', 'telegram'] },
  { category: 'service', label: '服务提醒', hint: '到期、流量、工单回复', channels: ['email', 'telegram'] },
  { category: 'marketing', label: '活动与群发', hint: '优惠活动、站点群发', channels: ['email'] },
]

// ---------------------------------------------------------------------------
// 倒计时
// ---------------------------------------------------------------------------
export const secondsLeft = (deadline: number, now: number) => Math.max(0, Math.ceil((deadline - now) / 1000))

/** 后端 BindCodeTTL：绑定码固定 10 分钟 */
export const BIND_CODE_TTL_MS = 10 * 60_000

/**
 * 绑定码的本地截止时刻（审计 C3）：取码响应只有绝对时间 expires_at，本机时钟有偏差时直接倒数会错。
 * 按收到响应的本地时刻起算，剩余时长夹在 (0, 10 分钟] 里；落在外面（时钟偏差、解析失败）就按 10 分钟算。
 */
export function bindDeadline(expiresAt: string, receivedAt: number): number {
  const remaining = Date.parse(expiresAt) - receivedAt
  return receivedAt + (remaining > 0 && remaining <= BIND_CODE_TTL_MS ? remaining : BIND_CODE_TTL_MS)
}

/** 125 → 「2:05」 */
export const formatCountdown = (seconds: number) => `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`

/** 设计稿的数字编号后端没有；与后台一致显示 uuid 前 8 位（契约后台-03 通用事实） */
export const shortUserId = (id: string) => id.slice(0, 8)

/** 点开后 Telegram 自动发送 /start CODE（契约用户端-10 绑定码映射） */
export const telegramDeepLink = (bot: string, code: string) => `https://t.me/${encodeURIComponent(bot)}?start=${encodeURIComponent(code)}`

// ---------------------------------------------------------------------------
// 两步验证（GET v1/me/two-factor）
// ---------------------------------------------------------------------------
/** 恢复码剩这么多以下时提醒重新生成（同后台两步验证弹窗） */
export const RECOVERY_LOW = 3

/** 账号安全「两步验证」行的状态：只说开没开；恢复码快用完时提醒，平时剩几个在管理弹层里 */
export function twoFactorState(s: { enabled: boolean; recovery_codes: number }): { tone: 'ok' | 'warn' | 'off'; text: string } {
  if (!s.enabled) return { tone: 'off', text: '未开启' }
  if (s.recovery_codes === 0) return { tone: 'warn', text: '已开启，恢复码用完了' }
  if (s.recovery_codes < RECOVERY_LOW) return { tone: 'warn', text: `已开启，只剩 ${s.recovery_codes} 个恢复码` }
  return { tone: 'ok', text: '已开启' }
}

/** 管理弹层的状态说明 */
export function twoFactorLead(s: { enabled_at: string | null; recovery_codes: number }): string {
  const since = s.enabled_at ? `${loginAtLabel(s.enabled_at)} 开启，` : ''
  const low = s.recovery_codes < RECOVERY_LOW ? '，快用完了，建议重新生成' : ''
  return `${since}还剩 ${s.recovery_codes} 个恢复码${low}。`
}
