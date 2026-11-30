import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { formatCount } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Card, QueryView, Select, Table } from '../../../ui'
import { actionRateText, dayTotals, IMPORT_APP_LABEL, IMPORT_DEVICE_LABEL, importStatsSchema, shareRows, type ShareRow } from './importStatsModel'
import css from './subscription.module.css'

const RANGES = [
  { value: '7', label: '最近 7 天' },
  { value: '14', label: '最近 14 天' },
  { value: '30', label: '最近 30 天' },
]

export function ImportStats() {
  const api = useApi()
  const [range, setRange] = useState('7')
  const q = useQuery({
    queryKey: ['admin', 'nodes', 'subscription', 'import-stats', range],
    queryFn: ({ signal }) => api.get(`v1/subscription-import-stats?days=${range}`, importStatsSchema, { signal }),
    placeholderData: (prev) => prev,
  })
  return (
    <Card title="订阅导入页" flush aria-label="订阅导入页" extra={<Select aria-label="统计范围" value={range} onChange={(e) => setRange(e.target.value)} options={RANGES} />}>
      <QueryView query={q} rows={3} empty={null}>
        {(s) => {
          const views = s.days.reduce((n, d) => n + dayTotals(d).views, 0)
          return (
            <>
              <p className={css.importLead}>
                用户用浏览器打开订阅链接，看到的是一键导入页（选设备、选 App、点一下就加进去）。共打开 <b>{formatCount(views)}</b> 次，其中点了导入或复制的占 <b>{actionRateText(s.days)}</b>。
              </p>
              <div className={css.importShares}>
                <Shares title="设备" rows={shareRows(s.days, (d) => d.views, IMPORT_DEVICE_LABEL)} />
                <Shares title="一键导入点的 App" rows={shareRows(s.days, (d) => d.opens, IMPORT_APP_LABEL)} />
              </div>
              <Table
                label="导入页每日统计"
                rows={s.days}
                rowKey={(d) => d.date}
                empty="还没有统计数据。"
                columns={[
                  { key: 'date', header: '日期', mono: true, render: (d) => d.date },
                  { key: 'views', header: '打开', align: 'right', render: (d) => formatCount(dayTotals(d).views) },
                  { key: 'opens', header: '一键导入', align: 'right', render: (d) => formatCount(dayTotals(d).opens) },
                  { key: 'copies', header: '复制链接', align: 'right', render: (d) => formatCount(d.copies) },
                ]}
              />
            </>
          )
        }}
      </QueryView>
    </Card>
  )
}

function Shares({ title, rows }: { title: string; rows: ShareRow[] }) {
  return (
    <div>
      <div className={css.faint}>{title}</div>
      {rows.length === 0 ? (
        <div className={css.faint}>暂无</div>
      ) : (
        <ul className={css.importList}>
          {rows.map((r) => (
            <li key={r.key}>
              <span>{r.label}</span>
              <span className={css.faint}>
                {formatCount(r.n)} 次 · {r.pct}%
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
