import { useState } from 'react'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { formatCount, formatDateTime } from '../../../core/format'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Card, Pager, QueryView, SearchField, Select, StatStrip, Table, Toolbar, type TableColumn } from '../../../ui'
import { AccountLink, ActiveFilters, Callout, FilterPopover, IpLink } from '../../kit'
import { DebouncedInput } from './DebouncedInput'
import { requestCorrelation } from './request-correlation'
import { RequestLookup } from './RequestLookup'
import { gatewayEvidenceText, gatewayHistoryResponse, ANONYMOUS_FILTERS, HISTORY_KINDS, sourceText, type GatewayHistoryRow } from './gateway-history'
import css from '../guard/guard.module.css'
import detailCss from './GatewayHistory.module.css'

const PAGE = 50

/** 网关归档只作历史证据，不混入实时防御统计和封禁动作。 */
export function GatewayHistoryTab() {
  const { query } = useHashLocation()
  const request = query.get('request_id') ?? ''
  const go = (changes: Record<string, string>) => {
    const next = new URLSearchParams(query)
    for (const [k, v] of Object.entries(changes)) {
      if (v) next.set(k, v)
      else next.delete(k)
    }
    navigate('/security/logs/history', { replace: true, query: Object.fromEntries(next) })
  }
  return <div className={css.stack}>
    <RequestLookup raw={request} onSearch={(id) => go({ request_id: id })} />
    {!request && <HistoryList query={query} go={go} />}
  </div>
}

/** 精确查询时不挂载全档列表，因此不触发全档计数或无关归档的解封。 */
function HistoryList({ query, go }: { query: URLSearchParams; go: (changes: Record<string, string>) => void }) {
  const kind = query.get('kind') ?? ''
  const ip = query.get('ip') ?? ''
  const user = query.get('user_id') ?? ''
  const anonymous = query.get('anonymous') ?? ''
  const rawOffset = Number(query.get('o') ?? '0')
  const offset = Number.isSafeInteger(rawOffset) && rawOffset >= 0 ? rawOffset : 0
  const [expanded, setExpanded] = useState<string | null>(null)
  const api = useApi()
  const params = { kind, ip, user_id: user, anonymous, limit: PAGE, offset }
  const list = useQuery({
    queryKey: ['admin', 'guard', 'gateway-history', params],
    queryFn: ({ signal }) => api.get('v1/guard/gateway-history', gatewayHistoryResponse, { query: params, signal }),
    placeholderData: keepPreviousData,
    staleTime: 60_000,
  })
  const active = [
    ...(kind ? [{ key: 'kind', label: `类型 ${HISTORY_KINDS.find(([k]) => k === kind)?.[1] ?? kind}`, onClear: () => go({ kind: '', o: '' }) }] : []),
    ...(anonymous ? [{ key: 'anonymous', label: ANONYMOUS_FILTERS.find(([k]) => k === anonymous)?.[1] ?? anonymous, onClear: () => go({ anonymous: '', o: '' }) }] : []),
    ...(user ? [{ key: 'user', label: `账号 ${user.slice(0, 8)}`, onClear: () => go({ user_id: '', o: '' }) }] : []),
  ]
  const clearFilters = () => go({ kind: '', anonymous: '', user_id: '', o: '' })
  const columns: TableColumn<GatewayHistoryRow>[] = [
    { key: 'at', header: '原始时间', width: '168px', hideOnMobile: true, render: (r) => <span className={css.time}>{formatDateTime(r.at)}</span> },
    { key: 'kind', header: '类型', width: '100px', hideOnMobile: true, render: (r) => HISTORY_KINDS.find(([k]) => k === r.kind)?.[1] ?? r.kind },
    {
      key: 'request',
      header: '请求关联',
      width: '132px',
      hideOnMobile: true,
      render: (r) => {
        const correlation = requestCorrelation(r.request_id)
        return <span className={css.ellipsis} title={correlation.title}>{correlation.short}</span>
      },
    },
    { key: 'source', header: '账号与来源', render: (r) => <><span>{sourceText(r.ip, r.source_quality)}</span>{r.user_id && <div><AccountLink id={r.user_id} email={r.email} fallback="账号" className={css.link} /></div>}{r.ip && (r.source_quality === 'recorded' || r.source_quality === 'private') && <div><IpLink ip={r.ip} className={css.link}>查看 IP 画像</IpLink></div>}</> },
    { key: 'summary', header: '历史记录', render: (r) => <><span className={detailCss.content}>{r.summary}</span><small className="m-only">{formatDateTime(r.at)}</small><small className="m-only">{requestCorrelation(r.request_id).short}</small></> },
  ]
  return (
    <div className={css.stack}>
      <Toolbar>
        <SearchField aria-label="按历史 IP 筛选" placeholder="来源 IP" delay={300} value={ip} onChange={(v) => go({ ip: v, o: '' })} />
        <FilterPopover count={active.length} onClear={clearFilters}>
          <Select label="历史类型" emptyOption="全部类型" value={kind} options={HISTORY_KINDS.map(([value, label]) => ({ value, label }))} onChange={(e) => go({ kind: e.target.value, o: '' })} />
          <Select label="未关联分类" value={anonymous} options={ANONYMOUS_FILTERS.map(([value, label]) => ({ value, label }))} onChange={(e) => go({ anonymous: e.target.value, o: '' })} />
          <DebouncedInput label="账号 UUID" placeholder="完整的账号 UUID" value={user} onChange={(v) => go({ user_id: v, o: '' })} />
        </FilterPopover>
      </Toolbar>
      <ActiveFilters items={active} onClear={clearFilters} />
      <QueryView query={list} rows={5} isEmpty={() => false} empty={null}>
        {(d) => <>
          <StatStrip label="全部归档来源与身份汇总" items={[
            { label: '来源已记录', value: formatCount(d.summary.recorded) },
            { label: '回环来源', value: formatCount(d.summary.loopback) },
            { label: '私有 / 内网来源', value: formatCount(d.summary.private) },
            { label: '来源未记录', value: formatCount(d.summary.unknown) },
            { label: '有账号的记录', value: formatCount(d.summary.linked) },
            { label: '无账号的记录', value: formatCount(d.summary.anonymous) },
            { label: '关联账号（去重）', value: formatCount(d.summary.accounts) },
          ]} />
          {d.total === 0 ? <Callout>没有符合条件的网关历史。</Callout> : <Card className={detailCss.history} title="网关历史" flush>
            <Table<GatewayHistoryRow> label="网关历史记录" fixedLayout columns={columns} rows={d.rows} rowKey={(r) => r.source_id}
              onRowClick={(r) => setExpanded(expanded === r.source_id ? null : r.source_id)}
              expanded={{
                keys: new Set(expanded ? [expanded] : []),
                render: (r) => {
                  const correlation = requestCorrelation(r.request_id)
                  return <div className={detailCss.content}><p>来源编号：{r.source_id} · 导入批次：{r.batch_id}</p><p>请求关联：{correlation.detail} {correlation.full && <a href={href('/security/logs/history', { ...Object.fromEntries(query), request_id: correlation.full })}>用全号查订阅</a>}</p><pre className={detailCss.evidence}>{gatewayEvidenceText(r.evidence)}</pre></div>
                },
              }}
              footer={<Pager inline total={d.total} limit={PAGE} offset={offset} onChange={(o) => go({ o: String(o) })} />} />
          </Card>}
        </>}
      </QueryView>
    </div>
  )
}
