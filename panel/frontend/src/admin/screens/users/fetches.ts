// 用户详情「订阅记录」页签的日期区间（纯函数）。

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
