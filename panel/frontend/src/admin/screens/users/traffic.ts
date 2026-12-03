// 用户详情「流量」页签的整理逻辑：把后端的连续序列变成表格行、合计和条形占比。纯函数，不碰网络。

import type { SubscriptionTraffic } from './schemas'

export const TRAFFIC_VIEWS = [
  { value: 'day', label: '按日' },
  { value: 'hour', label: '按小时' },
] as const
export type TrafficView = (typeof TRAFFIC_VIEWS)[number]['value']

export interface TrafficRow {
  key: string
  /** 日期（按日）或「月-日 时:00」（按小时，本地时区） */
  label: string
  upload: number
  download: number
  billed: number
  /** 条形长度：本行扣量占序列最大扣量的百分比，0..100；整个序列都是 0 时全 0 */
  percent: number
}

interface TrafficTotals {
  upload: number
  download: number
  billed: number
}

const pad = (n: number) => String(n).padStart(2, '0')

/** 整点的本地时间「11-10 14:00」 */
export function hourLabel(iso: string): string {
  const d = new Date(iso)
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:00`
}

function withPercent<T extends { billed: number }>(rows: readonly T[]): Array<T & { percent: number }> {
  const max = rows.reduce((m, r) => Math.max(m, r.billed), 0)
  return rows.map((r) => ({ ...r, percent: max > 0 ? Math.round((r.billed / max) * 100) : 0 }))
}

/** 表格行：新的在前，只留有流量的桶（没有流量的日子、小时不占行）；条形占比按完整序列的最大扣量算 */
export function trafficRows(t: SubscriptionTraffic, view: TrafficView): TrafficRow[] {
  const base =
    view === 'day'
      ? t.daily.map((p) => ({ key: p.day, label: p.day, upload: p.upload, download: p.download, billed: p.billed }))
      : t.hourly.map((p) => ({ key: p.at, label: hourLabel(p.at), upload: p.upload, download: p.download, billed: p.billed }))
  return withPercent(base)
    .reverse()
    .filter((r) => r.upload + r.download + r.billed > 0)
}

export function trafficTotals(rows: ReadonlyArray<Pick<TrafficRow, 'upload' | 'download' | 'billed'>>): TrafficTotals {
  return rows.reduce<TrafficTotals>(
    (s, r) => ({ upload: s.upload + r.upload, download: s.download + r.download, billed: s.billed + r.billed }),
    { upload: 0, download: 0, billed: 0 },
  )
}
