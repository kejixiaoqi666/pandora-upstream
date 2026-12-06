import { useState } from 'react'
import { formatBytes, formatDateTime } from '../../../core/format'
import { href } from '../../../core/router'
import { Empty, FilterTabs, QueryView, Segmented, StatStrip, Table, Tag, type TableColumn } from '../../../ui'
import { IpLink } from '../../kit'
import { convertedRate, filterOverseas, OVERSEAS_WINDOWS, type OverseasFilter, type OverseasItem, type OverseasWindow } from './overseas'
import { useOverseas } from './queries'
import { traceUserLabel } from './trace'
import sec from './security.module.css'
import css from './trace.module.css'

const WIN_OPTIONS = OVERSEAS_WINDOWS.map(([value, label]) => ({ value, label }))

const columns: TableColumn<OverseasItem>[] = [
  {
    key: 'user',
    header: '账号',
    render: (r) => (
      <a className={sec.logLink} href={href(`/users/list/${encodeURIComponent(r.user_id)}`)}>
        {traceUserLabel({ id: r.user_id, email: r.email, status: r.status })}
      </a>
    ),
  },
  { key: 'at', header: '注册时间', width: '168px', hideOnMobile: true, render: (r) => formatDateTime(r.registered_at) },
  {
    key: 'ip',
    header: '注册 IP · 归属地',
    render: (r) => (
      <>
        <span className={sec.mono}><IpLink ip={r.ip} /></span>
        <span className={css.sub}>{r.geo}</span>
        {r.network_kind === 'datacenter' && (
          <>
            {' '}
            <Tag tone="warn">机房</Tag>
          </>
        )}
      </>
    ),
  },
  { key: 'same', header: '同 IP 注册', width: '96px', align: 'right', hideOnMobile: true, render: (r) => r.same_ip },
  { key: 'used', header: '已用流量', width: '112px', align: 'right', hideOnMobile: true, render: (r) => (r.traffic_used === null ? '没有订阅' : formatBytes(r.traffic_used)) },
  { key: 'conv', header: '转正', width: '84px', render: (r) => (r.converted ? <Tag tone="neutral">已转正</Tag> : <Tag tone="neutral">未用</Tag>) },
]

/** 风控页「境外注册」视图：注册 IP 在境外的账号，只看不拦 */
export function OverseasView() {
  const [win, setWin] = useState<OverseasWindow>('30d')
  const [filter, setFilter] = useState<OverseasFilter>('all')
  const q = useOverseas(win)
  const d = q.data
  const stats = d
    ? [
        { label: '注册账号', value: d.registered.toLocaleString('zh-CN') + (d.capped ? '+' : '') },
        { label: '境外注册', value: d.overseas.toLocaleString('zh-CN') },
        { label: '已转正（用满 1 GiB）', value: `${d.converted.toLocaleString('zh-CN')} · ${convertedRate(d)}` },
        { label: '共用出口未计', value: d.shared_skipped.toLocaleString('zh-CN') },
      ]
    : undefined
  const tabs = d
    ? [
        { value: 'all' as const, label: '全部', count: d.items.length },
        { value: 'converted' as const, label: '已转正', count: d.items.filter((i) => i.converted).length },
        { value: 'idle' as const, label: '未转正', count: d.items.filter((i) => !i.converted).length },
      ]
    : [{ value: 'all' as const, label: '全部' }]

  return (
    <div className={sec.stack}>
      <div className={sec.toolbar}>
        <Segmented label="时间窗" options={WIN_OPTIONS} value={win} onChange={setWin} />
        <span className={sec.spacer} />
        <span className={sec.faint}>注册 IP 不在中国大陆、香港、澳门的账号；开 VPN 注册很常见，只作线索，不改风险等级</span>
      </div>
      <StatStrip label="境外注册概览" items={stats} count={4} />
      {d && d.countries.length > 0 && (
        <p className={css.note}>
          按地区：
          {d.countries.slice(0, 8).map((c, i) => (
            <span key={c.country}>
              {i > 0 && '、'}
              {c.country} {c.accounts}
              {c.converted > 0 && `（转正 ${c.converted}）`}
            </span>
          ))}
          {d.unknown > 0 && ` · 查不到归属地 ${d.unknown} 个`}
        </p>
      )}
      <QueryView query={q} rows={6} isEmpty={(r) => r.items.length === 0} empty={<Empty bare title="这段时间没有境外注册的账号" description="共用出口（同一 IP 注册 20 个以上）上的注册不计入。" />}>
        {(r) => (
          <>
            <FilterTabs label="按是否转正筛选" items={tabs} value={filter} onChange={setFilter} />
            <Table boxed label="境外注册的账号" rows={filterOverseas(r.items, filter)} rowKey={(x) => x.user_id} columns={columns} />
            {r.items_capped && <p className={css.note}>只列出最新的 500 个，汇总按全部算。</p>}
            {r.capped && <p className={css.note}>这段时间注册太多，只看了最新的 20000 条注册记录。</p>}
          </>
        )}
      </QueryView>
    </div>
  )
}
