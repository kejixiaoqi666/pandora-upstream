// 节点带宽图：近 24 小时按整点分桶、峰值与坐标轴文案（12-07 从 logic.ts 拆出，只搬不改）

import { trimDecimals } from '../../../core/format'
import type { MetricPoint } from './schemas'

// ---------------------------------------------------------------------------
// 带宽：近 24 小时按整点分桶，每桶取 (rx+tx)×8/1e6 的均值（Mbps）
// ---------------------------------------------------------------------------
export type BandwidthBucket = { start: number; mbps: number | null }

export function bandwidthBuckets(points: readonly MetricPoint[], now: Date = new Date()): BandwidthBucket[] {
  const end = new Date(now)
  end.setMinutes(0, 0, 0)
  const start = end.getTime() - 23 * 3600_000
  const sums = Array.from({ length: 24 }, () => ({ total: 0, n: 0 }))
  for (const p of points) {
    const t = new Date(p.at).getTime()
    const i = Math.floor((t - start) / 3600_000)
    if (i < 0 || i > 23) continue
    sums[i]!.total += ((p.rx_speed + p.tx_speed) * 8) / 1e6
    sums[i]!.n += 1
  }
  return sums.map((s, i) => ({ start: start + i * 3600_000, mbps: s.n ? Number(trimDecimals(s.total / s.n, 1)) : null }))
}

/** 带宽曲线标题里的峰值：最大的非空桶；全空或最大值 ≤ 0 时返回 null；并列取更早的 */
export function bandwidthPeak(buckets: readonly BandwidthBucket[]): { mbps: number; start: number } | null {
  let best: { mbps: number; start: number } | null = null
  for (const b of buckets) {
    if (b.mbps === null || b.mbps <= 0) continue
    if (!best || b.mbps > best.mbps || (b.mbps === best.mbps && b.start < best.start)) best = { mbps: b.mbps, start: b.start }
  }
  return best
}

/** 桶开始时刻的日子说法：与 now 同一本地日「今天」，前一天「昨天」，更早「M月D日」（模块内用，不导出） */
function dayWord(start: number, now: Date): string {
  const s = new Date(start)
  const sY = s.getFullYear()
  const sM = s.getMonth()
  const sD = s.getDate()

  const nY = now.getFullYear()
  const nM = now.getMonth()
  const nD = now.getDate()

  if (sY === nY && sM === nM && sD === nD) return '今天'

  const y = new Date(now)
  y.setDate(y.getDate() - 1)
  if (sY === y.getFullYear() && sM === y.getMonth() && sD === y.getDate()) return '昨天'

  return `${sM + 1}月${sD}日`
}

/** 悬停读数：「昨天 23:00–24:00」「今天 14:00–15:00」（结束整点为 0 点时写 24:00） */
export function bucketRangeLabel(start: number, now: Date): string {
  const s = new Date(start)
  const hStart = s.getHours()
  const hStartStr = String(hStart).padStart(2, '0')
  const hEndStr = hStart === 23 ? '24:00' : `${String(hStart + 1).padStart(2, '0')}:00`
  const day = dayWord(start, now)
  return `${day} ${hStartStr}:00–${hEndStr}`
}

/** 标题峰值：「峰值 393.1 Mbps · 昨天 23:00」；没有峰值回 null */
export function bandwidthPeakLabel(peak: { mbps: number; start: number } | null, now: Date): string | null {
  if (!peak) return null
  const s = new Date(peak.start)
  const hStr = `${String(s.getHours()).padStart(2, '0')}:00`
  const day = dayWord(peak.start, now)
  return `峰值 ${peak.mbps} Mbps · ${day} ${hStr}`
}

/** x 轴刻度：第 0、6、12、18、23 桶的开始整点「HH:00」，带桶序号（定位用） */
export function bandwidthAxis(buckets: readonly BandwidthBucket[]): Array<{ index: number; label: string }> {
  const indices = [0, 6, 12, 18, 23]
  const axis: Array<{ index: number; label: string }> = []
  for (const index of indices) {
    const b = buckets[index]
    if (b) {
      const h = new Date(b.start).getHours()
      axis.push({ index, label: `${String(h).padStart(2, '0')}:00` })
    }
  }
  return axis
}
