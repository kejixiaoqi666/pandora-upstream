import { z } from 'zod'
import { formatPercent } from '../../../core/format'

// 订阅导入页统计（GET v1/subscription-import-stats）：用浏览器打开订阅链接看到的「一键导入」页的打开与点击。

export const importStatsSchema = z.object({
  days: z.array(
    z.object({
      date: z.string(),
      views: z.record(z.string(), z.number().int()),
      copies: z.number().int(),
      opens: z.record(z.string(), z.number().int()),
    }),
  ),
  devices: z.array(z.string()),
  apps: z.array(z.string()),
})
export type ImportStats = z.infer<typeof importStatsSchema>
type Day = ImportStats['days'][number]

export const IMPORT_DEVICE_LABEL: Readonly<Record<string, string>> = {
  ios: 'iPhone / iPad',
  android: '安卓',
  mac: 'Mac',
  windows: 'Windows',
  other: '其他',
}

export const IMPORT_APP_LABEL: Readonly<Record<string, string>> = {
  'clash-verge': 'Clash Verge',
  'clash-meta-android': 'Clash Meta for Android',
  'clash-mi': 'Clash Mi',
  flclash: 'FlClash',
  shadowrocket: 'Shadowrocket',
  stash: 'Stash',
  nextin: '星拓 Nextin',
  hiddify: 'Hiddify',
  'sing-box': 'sing-box',
}

const sum = (m: Record<string, number>) => Object.values(m).reduce((a, b) => a + b, 0)

/** 某一天：打开数、复制数、一键导入数 */
export const dayTotals = (d: Day) => ({ views: sum(d.views), copies: d.copies, opens: sum(d.opens) })

export interface ShareRow {
  key: string
  label: string
  n: number
  /** 占合计的比例，0–1 */
  ratio: number
}

/** 把若干天的计数合并后按次数从多到少排，占比按合计算；0 次的不列 */
export function shareRows(days: Day[], pick: (d: Day) => Record<string, number>, labels: Readonly<Record<string, string>>): ShareRow[] {
  const total: Record<string, number> = {}
  for (const d of days) for (const [k, n] of Object.entries(pick(d))) total[k] = (total[k] ?? 0) + n
  const all = sum(total)
  return Object.entries(total)
    .filter(([, n]) => n > 0)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([key, n]) => ({ key, label: labels[key] ?? key, n, ratio: n / all }))
}

/** 点击率：一键导入 + 复制 占打开数的比例；没打开过写「—」 */
export function actionRateText(days: Day[]): string {
  let views = 0
  let acts = 0
  for (const d of days) {
    const t = dayTotals(d)
    views += t.views
    acts += t.opens + t.copies
  }
  return formatPercent(views === 0 ? null : Math.min(1, acts / views))
}
