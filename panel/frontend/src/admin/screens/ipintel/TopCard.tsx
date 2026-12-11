import { useState } from 'react'
import { agoText, formatCount, relativeTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useOpenTrace } from '../../kit'
import { Card, QueryView, Segmented, Tag } from '../../../ui'
import { NETWORK_KIND_LABEL } from '../../network-kind'
import { kindTone } from '../defense/sources'
import { useIPTop } from './queries'
import { OWNER_FROM_LABEL, TOP_METRIC_LABEL, TOP_METRICS, topBarWidths, topDetailText, topOpensArchive, topValue, traceQuery, type TopMetric } from './logic'
import type { IPTop, IPTopEntry } from './schemas'
import css from './ipintel.module.css'

const METRIC_OPTIONS = TOP_METRICS.map((value) => ({ value, label: TOP_METRIC_LABEL[value] }))

/** 排行：窗口内被封次数最多、命中防御事件最多的来源；被封过的点一行在下面的档案里搜它，没封过的去溯源 */
export function TopCard({ days, onSearch }: { days: 7 | 30; onSearch: (ip: string) => void }) {
  const [metric, setMetric] = useState<TopMetric>('bans')
  const top = useIPTop(days)
  return (
    <Card
      title="最常被拦的来源"
      subtitle={`近 ${days} 天`}
      extra={<Segmented label="排行口径" options={METRIC_OPTIONS} value={metric} onChange={(v) => setMetric(v === 'events' ? 'events' : 'bans')} />}
    >
      <QueryView query={top} rows={5} isEmpty={(d) => d.by_bans.length === 0 && d.by_events.length === 0} empty={<p className={css.note}>这个窗口里还没有被封或被拦的来源。</p>}>
        {(d) => <Rank list={metric === 'bans' ? d.by_bans : d.by_events} metric={metric} onSearch={onSearch} d={d} />}
      </QueryView>
    </Card>
  )
}

function Rank({ list, metric, onSearch, d }: { list: IPTopEntry[]; metric: TopMetric; onSearch: (ip: string) => void; d: IPTop }) {
  const openTrace = useOpenTrace()
  if (list.length === 0) return <p className={css.note}>{metric === 'bans' ? `近 ${d.days} 天没有新的封禁。` : `近 ${d.days} 天没有命中防御的来源。`}</p>
  const widths = topBarWidths(list.map((e) => topValue(e, metric)))
  return (
    <ol className={css.rank}>
      {list.map((e, i) => {
        const ip = traceQuery(e.prefix).ip
        const label = e.owner || (e.net.asn ? `AS${e.net.asn}${e.net.as_name ? ` ${e.net.as_name}` : ''}` : '归属未知')
        const open = () => (topOpensArchive(e) ? onSearch(ip) : openTrace ? openTrace({ kind: 'ip', key: ip }) : navigate('/security/todo/trace', { query: { ip } }))
        return (
          <li key={e.prefix}>
            <button type="button" className={css.rankRow} onClick={open} aria-label={`${e.prefix}，${TOP_METRIC_LABEL[metric]} ${topValue(e, metric)}`}>
              <span className={css.rankNo}>{i + 1}</span>
              <span className={css.cellSrc}>
                <span className={css.ip}>{e.prefix}</span>
                <span className={css.owner}>
                  <Tag tone={kindTone(e.net.kind)}>{NETWORK_KIND_LABEL[e.net.kind]}</Tag>
                  <span>{label}</span>
                  {e.owner_from && <span className={css.from}>{OWNER_FROM_LABEL[e.owner_from]}</span>}
                  {e.live && <Tag tone="danger">正被封</Tag>}
                  {e.bans === 0 && <Tag tone="neutral">没封过</Tag>}
                </span>
                <span className={css.sub2}>
                  {topDetailText(e, metric)}
                  {e.last_seen ? ` · 最近 ${agoText(relativeTime(e.last_seen))}` : ''}
                </span>
              </span>
              <span className={css.barTrack} data-cat="bar">
                <span className={css.barFill} style={{ width: `${widths[i]}%`, display: 'block' }} />
              </span>
              <span className={css.barNum}>
                {formatCount(topValue(e, metric))}
                {metric === 'bans' ? ' 次' : ''}
              </span>
            </button>
          </li>
        )
      })}
    </ol>
  )
}
