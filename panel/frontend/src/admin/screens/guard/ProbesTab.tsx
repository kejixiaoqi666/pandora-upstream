import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { Callout } from '../../kit'
import { Card, QueryView, Segmented, StatStrip, Table, type TableColumn } from '../../../ui'
import { countText } from './logic'
import { useGuardProbes } from './queries'
import type { GuardProbePath } from './schemas'
import css from './guard.module.css'

const DAYS = [
  { value: '1', label: '1 天' },
  { value: '7', label: '7 天' },
  { value: '30', label: '30 天' },
] as const

/** 探测路径：公开入口上没有对应页面的请求，扫描器在撞什么路径、用什么工具 */
export function ProbesTab() {
  const [days, setDays] = useState(7)
  const q = useGuardProbes(days)
  const columns: TableColumn<GuardProbePath>[] = [
    { key: 'path', header: '路径', render: (r) => <span className={`${css.mono} ${css.ellipsis}`} title={r.path}>{r.path}</span> },
    { key: 'hits', header: '次数', width: '90px', align: 'right', render: (r) => <span className={css.mono}>{countText(r.hits)}</span> },
    { key: 'sources', header: '来源数', width: '90px', align: 'right', hideOnMobile: true, render: (r) => <span className={css.mono}>{r.sources > 0 ? `≈${countText(r.sources)}` : '—'}</span> },
    { key: 'classes', header: '客户端', width: '240px', hideOnMobile: true, render: (r) => <span className={`${css.ellipsis} ${css.muted}`}>{r.classes.slice(0, 3).map((c) => `${c.name} ${c.n}`).join('、')}</span> },
    { key: 'last', header: '最近一次', width: '170px', hideOnMobile: true, render: (r) => <span className={css.mono}>{formatDateTime(r.last_at)}</span> },
  ]
  return (
    <div className={css.stack}>
      <div className={css.toolbar}>
        <Segmented label="统计窗口" options={DAYS} value={String(days)} onChange={(v) => setDays(Number(v))} />
        <span className={css.spacer} />
        <span className={css.faint}>只统计，不拦截；路径里像令牌的段已打码，不记来源地址</span>
      </div>
      <QueryView query={q} rows={5} isEmpty={(d) => d.hits === 0} empty={<Callout>这段时间没有收到探测请求。</Callout>}>
        {(d) => (
          <>
            <StatStrip
              label="探测概况"
              count={3}
              items={[
                { label: '探测请求', value: countText(d.hits) },
                { label: '不同路径', value: countText(d.paths.length) },
                { label: '最多的工具', value: d.classes[0] ? `${d.classes[0].name}（${countText(d.classes[0].n)}）` : '—' },
              ]}
            />
            <Card flush title="被撞得最多的路径" subtitle="最多列前 100 条，按次数从多到少">
              <Table<GuardProbePath> label="探测路径" columns={columns} rows={d.paths} rowKey={(r) => r.path} footer={<span className={css.footText}>共 {d.paths.length} 条</span>} />
            </Card>
            <Card flush title="客户端类别" subtitle="按用户代理归类；browser 是普通浏览器，empty 是没带用户代理">
              {d.classes.map((c) => (
                <div key={c.name} className={css.shareRow}>
                  <span className={css.shareLabel}>{c.name}</span>
                  <span className={css.shareBar} aria-hidden="true">
                    <span className={css.shareFill} style={{ width: `${Math.max(Math.round((c.n * 100) / d.hits), 1)}%` }} />
                  </span>
                  <span className={css.mono}>{Math.round((c.n * 100) / d.hits)}%</span>
                  <span className={`${css.mono} ${css.faint}`}>{countText(c.n)} 次</span>
                </div>
              ))}
            </Card>
          </>
        )}
      </QueryView>
    </div>
  )
}
