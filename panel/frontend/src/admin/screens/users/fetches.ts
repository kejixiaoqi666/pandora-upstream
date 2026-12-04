// 订阅拉取的纯函数：用户详情「订阅记录」页签的日期区间，与风控页签共用的 IP 打码。

/** 区间选项：天数含今天（UTC 日），后端一次最多查一年 */
export const FETCH_RANGES = [
  { value: '7', label: '近 7 天' },
  { value: '30', label: '近 30 天' },
  { value: '90', label: '近 90 天' },
  { value: '365', label: '近一年' },
] as const
export type FetchRange = (typeof FETCH_RANGES)[number]['value']

const DAY_MS = 86_400_000

/** 今天往前数 days 天（含今天），按 UTC 日 */
export function fetchRange(days: FetchRange, now: Date): { from: string; to: string } {
  const n = Number(days)
  const day = (t: number) => new Date(t).toISOString().slice(0, 10)
  return { from: day(now.getTime() - (n - 1) * DAY_MS), to: day(now.getTime()) }
}

/** 与 identity/service/trace.go 的 maskIP 同口径 */
export function maskIp(ip: string): string {
  let s = ip.trim()
  if (!s) return ''
  if (s.toLowerCase().startsWith('::ffff:')) s = s.slice(7)
  if (s.includes('.') && /^\d+\.\d+\.\d+\.\d+$/.test(s)) {
    const [a, b] = s.split('.')
    return `${a}.${b}.*.*`
  }
  if (s.includes(':')) {
    const parts = s.split(':')
    if (parts.length >= 2) return `${parts[0]}:${parts[1]}:*`
  }
  return '*'
}
