// ---------------------------------------------------------------------------
// 金额：后端一律给分（int64），展示 ÷100 保留两位。整个系统只有人民币（10-16），没有币种参数。
// ---------------------------------------------------------------------------
export function formatMoney(minor: number): string {
  const sign = minor < 0 ? '-' : ''
  const abs = Math.abs(minor)
  const units = Math.floor(abs / 100)
  const cents = String(abs % 100).padStart(2, '0')
  const grouped = String(units).replace(/\B(?=(\d{3})+(?!\d))/g, ',')
  return `${sign}¥${grouped}.${cents}`
}

/** 金额的纯数字「12.50」：填进输入框、复制给别处用，不带「¥」和千分位。给人看的金额用 formatMoney */
export function moneyInput(minor: number): string {
  return (minor / 100).toFixed(2)
}

/** 小数最多留 digits 位，末尾的 0 去掉：2.50 → "2.5"，3.00 → "3"。倍率、折扣、图表刻度这类用 */
export function trimDecimals(n: number, digits: number): string {
  return String(Number(n.toFixed(digits)))
}

/** 速率：入参 kbps，写「50 Mbps」「1.5 Mbps」（最多三位小数） */
export function formatMbps(kbps: number): string {
  return `${trimDecimals(kbps / 1000, 3)} Mbps`
}

// ---------------------------------------------------------------------------
// 计数：整数千分位，12408 → 12,408（小数截掉，计数不该有小数）。
// ---------------------------------------------------------------------------
export function formatCount(n: number): string {
  const sign = n < 0 ? '-' : ''
  return sign + String(Math.abs(Math.trunc(n))).replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}

// ---------------------------------------------------------------------------
// 流量：字节 → 「18.6 TB / 1.80 TB / 540 GB」，三位有效数字、1024 进制。
// DASH-01 冻结契约的字节是 numeric 聚合出的十进制字符串，可能超过 2^53，
// 要求 BigInt 安全：不先转 number，全程整数运算再拼小数，四舍五入。
// ---------------------------------------------------------------------------
const BYTE_UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB'] as const
/** 1 GiB 的字节数（界面写 GB，1024 进制） */
export const GIB = 1024 ** 3

export function formatBytes(value: string | number | bigint): string {
  let n = BigInt(value)
  const sign = n < 0n ? '-' : ''
  if (n < 0n) n = -n
  let unit = 1n
  let i = 0
  while (i < BYTE_UNITS.length - 1 && n >= unit * 1024n) {
    unit *= 1024n
    i++
  }
  if (i === 0) return `${sign}${n} B`
  const whole = n / unit
  const decimals = whole < 10n ? 2 : whole < 100n ? 1 : 0
  const scale = 10n ** BigInt(decimals)
  const scaled = (n * scale + unit / 2n) / unit
  const frac = decimals ? `.${String(scaled % scale).padStart(decimals, '0')}` : ''
  return `${sign}${scaled / scale}${frac} ${BYTE_UNITS[i]}`
}

// ---------------------------------------------------------------------------
// 相对时间：设计稿的「刚刚 / 2 分钟 / 6 分钟」口径，超过一天给 MM-DD。
// ---------------------------------------------------------------------------
export function relativeTime(at: Date | string, now: Date = new Date()): string {
  const then = typeof at === 'string' ? new Date(at) : at
  const seconds = Math.max(0, Math.floor((now.getTime() - then.getTime()) / 1000))
  if (seconds < 60) return '刚刚'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes} 分钟`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时`
  const mm = String(then.getMonth() + 1).padStart(2, '0')
  const dd = String(then.getDate()).padStart(2, '0')
  return `${mm}-${dd}`
}

/** relativeTime 的「N 分钟 / N 小时」补「前」，「刚刚」与日期（MM-DD）原样 */
export function agoText(rel: string): string {
  return /(分钟|小时)$/.test(rel) ? `${rel}前` : rel
}

/** 浏览器本地时区的 YYYY-MM-DD */
export function localDate(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

// ---------------------------------------------------------------------------
// 绝对时间（浏览器本地时区）：2026-09-24 08:30；解析不了原样返回，不抛错。
// ---------------------------------------------------------------------------
export function formatDateTime(at: Date | string): string {
  const d = typeof at === 'string' ? new Date(at) : at
  if (Number.isNaN(d.getTime())) return String(at)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

/** 后端两位小数的百分比串去掉多余的 0："2.50" → "2.5"，"0.00" → "0"，"10.00" → "10"；不是十进制数时回 "0"。按字符串处理，不经过浮点 */
export function trimPercent(s: string): string {
  const t = s.trim()
  if (!/^\d+(\.\d+)?$/.test(t)) return '0'
  const [w = '0', f = ''] = t.split('.')
  const whole = w.replace(/^0+(?=\d)/, '') || '0'
  const frac = f.replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : whole
}

// ===========================================================================
// 显示规范（docs/style/display.md）：空值、百分比、地区、相对时间、到期、带时区的完整时间。
// 以下函数遇到空值（null、undefined、解析不了）一律回 EMPTY_VALUE，页面不另写「-」「无」「N/A」。
// ===========================================================================
export const EMPTY_VALUE = '—'

type Maybe<T> = T | null | undefined

function toDate(at: Maybe<Date | string>): Date | null {
  if (at == null || at === '') return null
  const d = typeof at === 'string' ? new Date(at) : at
  return Number.isNaN(d.getTime()) ? null : d
}

/** 百分比：入参是比例（0.42 → 42%），取整；大于 0 小于 1% 写「<1%」，不出现 0.0%。 */
export function formatPercent(ratio: Maybe<number>): string {
  if (ratio == null || !Number.isFinite(ratio)) return EMPTY_VALUE
  const pct = ratio * 100
  if (pct > 0 && pct < 1) return '<1%'
  return `${Math.round(pct) || 0}%`
}

/**
 * 留一位小数的百分比：差零点几就要紧的才用（成功率、丢包），一般占比用 formatPercent。
 * 99.4%、100%；大于 0 小于 0.1% 写「<0.1%」，不到 100% 的不进位成 100%。
 */
export function formatPercentFine(ratio: Maybe<number>): string {
  if (ratio == null || !Number.isFinite(ratio)) return EMPTY_VALUE
  const pct = ratio * 100
  if (pct > 0 && pct < 0.1) return '<0.1%'
  if (pct < 100 && pct > 99.9) return '99.9%'
  return `${trimDecimals(pct, 1)}%`
}

/** 环比、同比：带正负号、一位小数，「+12.4%」「−3.1%」「0.0%」 */
export function formatChange(ratio: number): string {
  const pct = Math.round(ratio * 1000) / 10
  if (pct === 0) return '0.0%'
  return `${pct > 0 ? '+' : '−'}${Math.abs(pct).toFixed(1)}%`
}

// 地区名：中文短名，香港、澳门、台湾不用 Intl 给的长称。英文全称只放悬停提示。
const REGION_SHORT_ZH: Readonly<Record<string, string>> = { HK: '香港', MO: '澳门', TW: '台湾' }

export interface RegionLabel {
  /** ISO 3166-1 两位大写代码 */
  code: string
  /** 中文简称，如「马来西亚」 */
  name: string
  /** 英文全称，放悬停提示 */
  english: string
}

/** 两位国家或地区代码 → 代码、中文简称、英文全称；不是认得的代码时回 null（页面显示「—」，不放旗）。 */
export function regionLabel(code: Maybe<string>): RegionLabel | null {
  const c = (code ?? '').trim().toUpperCase()
  if (!/^[A-Z]{2}$/.test(c)) return null
  let zh: string | undefined
  let en: string | undefined
  try {
    zh = new Intl.DisplayNames(['zh-Hans'], { type: 'region', fallback: 'none' }).of(c)
    en = new Intl.DisplayNames(['en'], { type: 'region', fallback: 'none' }).of(c)
  } catch {
    return null
  }
  if (!zh || !en || c === 'ZZ') return null
  return { code: c, name: REGION_SHORT_ZH[c] ?? zh, english: en }
}

/** 「MY 马来西亚」；认不出回「—」。 */
export function formatRegion(code: Maybe<string>): string {
  const r = regionLabel(code)
  return r ? `${r.code} ${r.name}` : EMPTY_VALUE
}

const pad2 = (n: number) => String(n).padStart(2, '0')
const hhmm = (d: Date) => `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
const DAY_MS = 86_400_000

/** 日期 YYYY-MM-DD；给了 timeZone 按它算，没给或时区名无效时用浏览器本地时区。解析不了回「—」 */
export function formatDate(at: Maybe<Date | string>, timeZone?: string): string {
  const d = toDate(at)
  if (!d) return EMPTY_VALUE
  if (timeZone) {
    try {
      return new Intl.DateTimeFormat('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' }).format(d)
    } catch {
      // 时区名无效，落到本地时区
    }
  }
  return localDate(d)
}

/** 时刻 HH:mm；时区口径同 formatDate */
export function formatClock(at: Maybe<Date | string>, timeZone?: string): string {
  const d = toDate(at)
  if (!d) return EMPTY_VALUE
  if (timeZone) {
    try {
      return new Intl.DateTimeFormat('en-GB', { timeZone, hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(d)
    } catch {
      // 时区名无效，落到本地时区
    }
  }
  return hhmm(d)
}

/** 两个时刻相差几个日历日（本地时区，b 减 a）；按当天零点算，夏令时也不会差一天。 */
function calendarDays(a: Date, b: Date): number {
  const da = new Date(a.getFullYear(), a.getMonth(), a.getDate()).getTime()
  const db = new Date(b.getFullYear(), b.getMonth(), b.getDate()).getTime()
  return Math.round((db - da) / DAY_MS)
}

/**
 * 相对时间：7 天内写相对（刚刚、3 分钟前、5 小时前、昨天 14:05、3 天前；将来同理写「后」「明天」），
 * 更早或更晚写绝对时间（2026-11-30 14:05）。悬停的完整时间用 formatFullTime。
 */
export function formatRelativeTime(at: Maybe<Date | string>, now: Date = new Date()): string {
  const d = toDate(at)
  if (!d) return EMPTY_VALUE
  const diff = d.getTime() - now.getTime()
  const future = diff > 0
  const abs = Math.abs(diff)
  if (abs < 60_000) return '刚刚'
  const minutes = Math.floor(abs / 60_000)
  if (minutes < 60) return `${minutes} 分钟${future ? '后' : '前'}`
  const days = calendarDays(now, d)
  if (days === 0) return `${Math.floor(minutes / 60)} 小时${future ? '后' : '前'}`
  if (days === -1) return `昨天 ${hhmm(d)}`
  if (days === 1) return `明天 ${hhmm(d)}`
  if (Math.abs(days) < 7) return `${Math.abs(days)} 天${future ? '后' : '前'}`
  return formatDateTime(d)
}

/** 到期：按日历日算，「38 天后到期」「明天到期」「今天到期」「已到期」「已过期 3 天」。 */
export function formatExpiry(at: Maybe<Date | string>, now: Date = new Date()): string {
  const d = toDate(at)
  if (!d) return EMPTY_VALUE
  const days = calendarDays(now, d)
  if (d.getTime() <= now.getTime()) return days === 0 ? '已到期' : `已过期 ${-days} 天`
  if (days === 0) return '今天到期'
  if (days === 1) return '明天到期'
  return `${days} 天后到期`
}

/** 带时区的完整时间：2026-11-30 14:05:09 UTC+08:00（浏览器本地时区）。 */
export function formatFullTime(at: Maybe<Date | string>): string {
  const d = toDate(at)
  if (!d) return EMPTY_VALUE
  const offset = -d.getTimezoneOffset()
  const sign = offset >= 0 ? '+' : '-'
  const abs = Math.abs(offset)
  return `${formatDateTime(d)}:${pad2(d.getSeconds())} UTC${sign}${pad2(Math.floor(abs / 60))}:${pad2(abs % 60)}`
}

/** ID、哈希这类从中间截：保留头 head 个、尾 tail 个字符，中间一个省略号；不够长原样返回。 */
export function truncateMiddle(text: string, head = 8, tail = 6): string {
  const chars = [...text]
  if (chars.length <= head + tail + 1) return text
  return `${chars.slice(0, head).join('')}…${chars.slice(chars.length - tail).join('')}`
}
