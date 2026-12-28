import { useMemo, useState } from 'react'
import { formatCount, trimDecimals } from '../../../core/format'
import { Bytes, Percent, QueryView, Time } from '../../../ui'
import { useNow } from '../../kit'
import css from './detail.module.css'
import { bandwidthAxis, bandwidthBuckets, bandwidthPeak, bandwidthPeakLabel, bucketRangeLabel } from './bandwidth'
import { onlineUsersView } from './logic'
import { useNodeMetrics } from './queries'
import type { NodeRow } from './schemas'

const W = 240
const H = 100
const BUCKET_N = 24

/** Y 轴「好看的步长」：1 / 2 / 2.5 / 5 / 10 × 10^n */
function niceTicks(maxMbps: number): { top: number; step: number } {
  const max = Math.max(maxMbps * 1.1, 0.1)
  const raw = max / 3
  const mag = 10 ** Math.floor(Math.log10(raw))
  const nm = raw / mag
  const step = (nm <= 1 ? 1 : nm <= 2 ? 2 : nm <= 2.5 ? 2.5 : nm <= 5 ? 5 : 10) * mag
  const top = Math.ceil(max / step) * step
  return { top, step }
}

/** 单调三次样条折线（设计稿 ch 算法） */
function smoothPath(points: ReadonlyArray<readonly [number, number]>): string {
  const first = points[0]
  if (!first) return ''
  if (points.length === 1) return `M${first[0]},${first[1]}`
  // 相邻两点的斜率：m[i] 是 points[i] → points[i+1]
  const m: number[] = []
  for (let i = 0; i + 1 < points.length; i++) {
    const [x0, y0] = points[i]!
    const [x1, y1] = points[i + 1]!
    m.push((y1 - y0) / (x1 - x0 || 1))
  }
  const last = points.length - 1
  const t = points.map((_, i) => {
    if (i === 0) return m[0] ?? 0
    const prev = m[i - 1] ?? 0
    if (i === last) return prev
    const next = m[i] ?? 0
    return prev * next <= 0 ? 0 : 2 / (1 / prev + 1 / next)
  })
  let path = `M${first[0]},${first[1]}`
  for (let i = 0; i < last; i++) {
    const [x0, y0] = points[i]!
    const [x1, y1] = points[i + 1]!
    const dx = (x1 - x0) / 3
    path += `C${x0 + dx},${y0 + (t[i] ?? 0) * dx} ${x1 - dx},${y1 - (t[i + 1] ?? 0) * dx} ${x1},${y1}`
  }
  return path
}

function bucketMbps(b: { mbps: number | null }): number {
  return b.mbps ?? 0
}

export function NodeMonitor({ node }: { node: NodeRow }) {
  const now = useNow()
  const metrics = useNodeMetrics(node.id)
  const [hover, setHover] = useState<number | null>(null)
  const latest = metrics.data?.latest
  const cpu = latest ? latest.cpu_percent : node.cpu_percent

  const buckets = useMemo(() => bandwidthBuckets(metrics.data?.points ?? [], now), [metrics.data?.points, now])
  const vals = useMemo(() => buckets.map(bucketMbps), [buckets])
  const maxVal = useMemo(() => Math.max(1, ...vals), [vals])
  const { top, step } = useMemo(() => niceTicks(maxVal), [maxVal])
  const axis = useMemo(() => bandwidthAxis(buckets), [buckets])

  const pts = useMemo(() => {
    const x = (i: number) => (i * W) / (BUCKET_N - 1)
    const y = (v: number) => H - (v / top) * H
    return vals.map((v, i) => [x(i), y(v)] as const)
  }, [vals, top])

  const linePath = useMemo(() => smoothPath(pts), [pts])
  const areaPath = linePath ? `${linePath}L${W},${H}L0,${H}Z` : ''

  const tickCount = Math.round(top / step) + 1
  const ticks = useMemo(
    () =>
      Array.from({ length: tickCount }, (_, k) => ({
        yPct: 100 - (k * step / top) * 100,
        label: trimDecimals(k * step, 2),
      })),
    [tickCount, step, top],
  )

  const cur = hover ?? BUCKET_N - 1
  const curMbps = buckets[cur]?.mbps
  const curDisplay = curMbps == null ? '无数据' : `${curMbps} Mbps`
  const curRangeLabel = buckets[cur] ? bucketRangeLabel(buckets[cur].start, now) : ''

  // 标题小字：有数据时报峰值
  const peak = useMemo(() => bandwidthPeak(buckets), [buckets])
  const peakLabel = bandwidthPeakLabel(peak, now)

  const usersView = onlineUsersView(node)

  return (
    <div>
      <div className={css.kpis}>
        <div className={css.kpi} title={`在线 IP ${formatCount(node.online_ips)}`}>
          <div className={css.kpiLabel}>在线用户</div>
          <div className={css.kpiValue}>{usersView.value}</div>
          {usersView.note && <div className={css.faint}>{usersView.note}</div>}
        </div>
        <div className={css.kpi}>
          <div className={css.kpiLabel}>CPU</div>
          <div className={css.kpiValue}><Percent ratio={cpu == null ? null : cpu / 100} /></div>
        </div>
        <div className={css.kpi}>
          <div className={css.kpiLabel}>24h 流量</div>
          <div className={css.kpiValue}><Bytes value={node.traffic_bytes_24h} /></div>
        </div>
        <div className={css.kpi}>
          <div className={css.kpiLabel}>最近心跳</div>
          <div className={css.kpiValue}>{node.last_heartbeat_at ? <Time at={node.last_heartbeat_at} now={now} /> : '从未'}</div>
        </div>
      </div>

      <div className={`${css.chartBlock} ${css.chartBoxed}`}>
        <div className={css.chartHead}>
          <span className={css.chartTitle}>
            近 24 小时带宽
            {peakLabel !== null && <small className={css.chartSub}>{peakLabel}</small>}
          </span>
          {metrics.data !== undefined && metrics.data.points.length > 0 && (
            <span className={css.chartCur}>
              <span className={css.chartCurLine} aria-hidden="true" />
              <span className={css.chartCurLabel}>{curRangeLabel}</span>
              <span className={css.chartCurVal}>{curDisplay}</span>
            </span>
          )}
        </div>
        <div className={metrics.isPending ? css.chartBody : undefined}>
          <QueryView query={metrics} rows={3} isEmpty={(d) => d.points.length === 0} empty={<div className={css.faint}>{node.last_heartbeat_at ? '还没有数据：探针可能挂在这台服务器的控制节点上。' : '节点连上面板后开始记录。'}</div>}>
            {() => (
              <div className={css.chartGrid} role="img" aria-label="近 24 小时带宽曲线">
                <div className={css.yAxis}>
                  {ticks.map((t) => (
                    <span key={t.yPct} className={css.yTick} style={{ top: `${t.yPct}%` }}>
                      {t.label}
                    </span>
                  ))}
                </div>
                <div className={css.plot} onMouseLeave={() => setHover(null)}>
                  {ticks.map((t) => (
                    <span key={`g-${t.yPct}`} className={css.hGrid} style={{ top: `${t.yPct}%` }} />
                  ))}
                  <svg className={css.plotSvg} viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none">
                    {areaPath && <path d={areaPath} className={css.chartArea} />}
                    {linePath && (
                      <path d={linePath} fill="none" stroke="var(--chart-1)" strokeWidth={1.75} strokeLinecap="round" strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
                    )}
                  </svg>
                  {hover != null && (
                    <>
                      <span className={css.hoverV} style={{ left: `${(cur / (BUCKET_N - 1)) * 100}%` }} />
                      <span className={css.hoverDot} style={{ left: `${(cur / (BUCKET_N - 1)) * 100}%`, top: `${pts[cur]?.[1] ?? 0}%` }} />
                    </>
                  )}
                  <div className={css.hitRow}>
                    {vals.map((_, i) => {
                      const b = buckets[i]
                      const title = b
                        ? `${bucketRangeLabel(b.start, now)} · ${b.mbps == null ? '无数据' : `${b.mbps} Mbps`}`
                        : '无数据'
                      return (
                        <span key={i} className={css.hitCell} onMouseEnter={() => setHover(i)} title={title} />
                      )
                    })}
                  </div>
                </div>
                <span />
                <div className={css.xLabels} style={{ gridColumn: 2 }}>
                  {axis.map((t) => (
                    <span key={t.index} style={{ left: `${(t.index / (BUCKET_N - 1)) * 100}%` }}>
                      {t.label}
                    </span>
                  ))}
                </div>
              </div>
            )}
          </QueryView>
        </div>
      </div>
    </div>
  )
}
