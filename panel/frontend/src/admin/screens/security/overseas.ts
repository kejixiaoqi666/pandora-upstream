import { z } from 'zod'
import { formatPercent } from '../../../core/format'

// 境外注册观察（2026-11-10 第 3 批，后端 identity/handler/overseas.go，键逐个对上、全部必有）。

export const OVERSEAS_WINDOWS = [
  ['7d', '7 天'],
  ['30d', '30 天'],
  ['90d', '90 天'],
] as const
export type OverseasWindow = (typeof OVERSEAS_WINDOWS)[number][0]

export const overseasResponse = z.object({
  window: z.string(),
  since: z.string(),
  registered: z.number().int(),
  capped: z.boolean(),
  overseas: z.number().int(),
  shared_skipped: z.number().int(),
  unknown: z.number().int(),
  converted: z.number().int(),
  countries: z.array(z.object({ country: z.string(), accounts: z.number().int(), converted: z.number().int() })),
  items: z.array(
    z.object({
      user_id: z.string(),
      email: z.string(),
      status: z.string(),
      registered_at: z.string(),
      ip: z.string(),
      geo: z.string(),
      network_kind: z.string(),
      same_ip: z.number().int(),
      traffic_used: z.number().int().nullable(),
      converted: z.boolean(),
    }),
  ),
  items_capped: z.boolean(),
})
export type OverseasReport = z.output<typeof overseasResponse>
export type OverseasItem = OverseasReport['items'][number]

/** 转正率：境外账号里已用满 1 GiB 的占比，没有境外账号时为「—」 */
export function convertedRate(r: Pick<OverseasReport, 'overseas' | 'converted'>): string {
  return formatPercent(r.overseas === 0 ? null : r.converted / r.overseas)
}

/** 名单筛选：全部 / 已转正 / 未转正 */
export type OverseasFilter = 'all' | 'converted' | 'idle'

export function filterOverseas(items: readonly OverseasItem[], f: OverseasFilter): OverseasItem[] {
  if (f === 'converted') return items.filter((i) => i.converted)
  if (f === 'idle') return items.filter((i) => !i.converted)
  return [...items]
}
