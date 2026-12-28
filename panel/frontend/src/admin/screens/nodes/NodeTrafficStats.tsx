import { Bytes, Skeleton } from '../../../ui'
import { monthFigures, sinceNote, sinceText } from '../../traffic/model'
import { PeriodPicker, useTrafficPeriod } from '../../traffic/PeriodPicker'
import { useNodeTraffic } from '../../traffic/queries'
import { TrafficChart } from '../../traffic/TrafficChart'
import css from './detail.module.css'

/** 「流量统计」：这个节点的本月、上月、累计，下面按时间段看走势 */
export function NodeTrafficStats({ nodeId }: { nodeId: string }) {
  const [period, setPeriod] = useTrafficPeriod()
  const all = useNodeTraffic({ period: 'all' }, nodeId)
  const shown = useNodeTraffic(period, nodeId)
  const figures = all.data ? monthFigures(all.data) : null
  const note = shown.data && !shown.isPlaceholderData ? sinceNote(shown.data) : null

  const figure = (label: string, value: string | null, sub?: string | null) => (
    <div>
      <div className="text-label text-muted-foreground">
        {label}
        {sub != null && <span className="ml-2">{sub}</span>}
      </div>
      <div className="mt-0.5 text-heading font-semibold tabular-nums">{all.isPending ? <Skeleton width={72} height={18} /> : <Bytes value={value} />}</div>
    </div>
  )

  return (
    <section className={css.chartBoxed} aria-labelledby="node-traffic">
      <div className="flex flex-wrap items-center gap-2">
        <h2 id="node-traffic" className={css.chartTitle}>
          流量统计
          {note !== null && <small className={css.chartSub}>{note}</small>}
        </h2>
        <div className="ml-auto max-sm:ml-0">
          <PeriodPicker value={period} shown={shown.data} onChange={setPeriod} />
        </div>
      </div>
      <div className="mt-3 grid grid-cols-3 gap-4">
        {figure('本月', figures?.month ?? null)}
        {figure('上月', figures?.last ?? null)}
        {figure('累计', figures?.total ?? null, all.data ? sinceText(all.data) : null)}
      </div>
      <TrafficChart query={shown} period={period} onPeriod={setPeriod} quiet className="mt-3 min-h-80" />
    </section>
  )
}
