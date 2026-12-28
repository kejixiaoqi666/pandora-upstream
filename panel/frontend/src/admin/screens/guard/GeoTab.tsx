import { useState } from 'react'
import { formatPercent } from '../../../core/format'
import { Callout } from '../../kit'
import { Card, Percent, QueryView, Segmented, StatStrip } from '../../../ui'
import { countText, kindLabel, REGION_LABEL, shareRows, type ShareRow } from './logic'
import { useGuardAnalysis } from './queries'
import css from './guard.module.css'
import { NETWORK_KIND_LABEL } from '../../network-kind'

const DAYS = [
  { value: '1', label: '1 天' },
  { value: '7', label: '7 天' },
  { value: '30', label: '30 天' },
] as const

/** IP 归属分析：订阅拉取的来源都是什么网络、在哪里（离线库逐个归类，不外发任何地址） */
export function GeoTab() {
  const [days, setDays] = useState(7)
  const q = useGuardAnalysis(days)
  return (
    <div className={css.stack}>
      <div className={css.toolbar}>
        <Segmented label="统计窗口" options={DAYS} value={String(days)} onChange={(v) => setDays(Number(v))} />
        <span className={css.spacer} />
        <span className={css.faint}>按订阅拉取日志里的来源 IP 统计，每个 IP 只算一次身份、按拉取次数加权</span>
      </div>
      <QueryView query={q} rows={5} isEmpty={(d) => d.ips === 0} empty={<Callout>这段时间还没有订阅拉取记录。</Callout>}>
        {(d) => (
          <>
            {d.truncated && <Callout>只分析了拉取最多的前 5000 个 IP</Callout>}
            <StatStrip
              label="来源概况"
              count={3}
              items={[
                { label: '不同来源 IP', value: countText(d.ips) },
                { label: '拉取次数', value: countText(d.fetches) },
                { label: '机房占比', value: pctText(shareRows(d.kinds, d.fetches, NETWORK_KIND_LABEL), 'datacenter') },
              ]}
            />
            <Share title="来源网络的性质" rows={shareRows(d.kinds, d.fetches, NETWORK_KIND_LABEL)} />
            <Share title="大陆与境外" subtitle="港澳台算境外" rows={shareRows(d.regions, d.fetches, REGION_LABEL)} />
            <Share title="头部运营商（AS）" rows={shareRows(d.top_asns, d.fetches)} />
            <Share title="头部国家与地区" subtitle="按 ASN 登记国家" rows={shareRows(d.countries, d.fetches)} />
          </>
        )}
      </QueryView>
    </div>
  )
}

function pctText(rows: ShareRow[], key: string): string {
  const r = rows.find((x) => x.key === key)
  return formatPercent(r?.ratio ?? 0)
}

function Share({ title, subtitle, rows }: { title: string; subtitle?: string; rows: ShareRow[] }) {
  return (
    <Card flush title={title} subtitle={subtitle}>
      {rows.length === 0 ? (
        <p className={css.reasonRow}>
          <span className={css.muted}>没有数据。</span>
        </p>
      ) : (
        rows.map((r) => (
          <div key={r.key} className={css.shareRow}>
            <span className={css.shareLabel}>{r.label || kindLabel(r.key)}</span>
            <span className={css.shareBar} aria-hidden="true">
              <span className={css.shareFill} style={{ width: `${Math.max(r.ratio * 100, 1)}%` }} />
            </span>
            <Percent ratio={r.ratio} className={css.mono} />
            <span className={`${css.mono} ${css.faint}`}>{countText(r.ips)} 个 IP</span>
          </div>
        ))
      )}
    </Card>
  )
}
