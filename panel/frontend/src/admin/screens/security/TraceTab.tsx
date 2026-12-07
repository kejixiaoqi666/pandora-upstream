import { useState } from 'react'
import { formatDateTime, relativeTime } from '../../../core/format'
import { useHashLocation } from '../../../core/router'
import { Button, Empty, FilterTabs, QueryView, Segmented, StatStrip, Table, Tag, type TableColumn } from '../../../ui'
import { TraceRuleDialog } from './TraceRuleDialog'
import { useFailure, useRefreshTrace, useTraceActions, useTraceClients, useTraceIPs, useTraceReveal } from './queries'
import {
  ACTION_GROUPS,
  actionGroupLabel,
  clientFamilyLabel,
  subKindLabel,
  type TraceActionGroup,
  type TraceActionIP,
  datacenterShare,
  distinctIpText,
  fetchResultLabel,
  networkLabel,
  sharePct,
  TRACE_VIEWS,
  TRACE_WINDOWS,
  type TraceClient,
  type TraceOverview,
  type TraceView,
  type TraceWindow,
} from './trace'
import sec from './security.module.css'
import css from './trace.module.css'
import { AccountRanking, IPRanking, ListButton, SubscriberRanking } from './TraceRankings'

const VIEW_ITEMS = TRACE_VIEWS.map(([value, label]) => ({ value, label }))

const WIN_OPTIONS = TRACE_WINDOWS.map(([value, label]) => ({ value, label }))

const TRACE_VIEW_SET = new Set<string>(TRACE_VIEWS.map(([v]) => v))

function traceViewFromQuery(query: URLSearchParams): TraceView {
  const raw = query.get('view') ?? ''
  return TRACE_VIEW_SET.has(raw) ? (raw as TraceView) : 'ips'
}

export function TraceTab() {
  const { query } = useHashLocation()
  const [win, setWin] = useState<TraceWindow>('24h')
  const [view, setView] = useState<TraceView>(() => traceViewFromQuery(query))
  const ips = useTraceIPs(win)
  const since = ips.data?.since
  const { refresh, busy } = useRefreshTrace()

  return (
    <div className={sec.stack}>
      <div className={sec.toolbar}>
        <Segmented label="时间窗" options={WIN_OPTIONS} value={win} onChange={setWin} />
        {since && (
          <p className={`${css.note} ${css.toolbarNote}`}>
            自 {formatDateTime(since)} 起
            {win === '30d' && ' · 拉取日志只保留 31 天，最早一天可能不全'}
          </p>
        )}
        <Button size="sm" variant="secondary" disabled={busy} onClick={refresh}>
          {busy ? '刷新中…' : '刷新'}
        </Button>
      </div>

      <Overview overview={ips.data?.overview} />

      <FilterTabs label="排行" items={VIEW_ITEMS} value={view} onChange={setView} />

      {view === 'ips' && <IPRanking query={ips} />}
      {view === 'subscribers' && <SubscriberRanking win={win} />}
      {view === 'accounts' && <AccountRanking win={win} />}
      {view === 'clients' && <ClientRanking win={win} />}
      {view === 'actions' && <ActionRanking win={win} />}
    </div>
  )
}

/** 客户端排行：按客户端家族、按返回结果两张表；30 天不查（扫整张拉取日志会超时） */
function ClientRanking({ win }: { win: TraceWindow }) {
  const q = useTraceClients(win)
  if (win === '30d') return <Empty bare title="客户端排行最多看 7 天" description="切到 24 小时或 7 天再看。" />
  const cols = (label: (k: string) => string, rows: readonly TraceClient[], keyHeader: string): TableColumn<TraceClient>[] => [
    { key: 'key', header: keyHeader, render: (r) => <span title={r.key}>{label(r.key)}</span> },
    {
      key: 'fetches',
      header: '次数',
      align: 'right',
      render: (r) => (
        <>
          {r.fetches.toLocaleString('zh-CN')}
          <span className={css.sub}> {sharePct(r.fetches, rows)}%</span>
        </>
      ),
    },
    {
      key: 'failures',
      header: '失败',
      align: 'right',
      hideOnMobile: true,
      render: (r) => (r.failures > 0 ? <span className={css.bad}>{r.failures.toLocaleString('zh-CN')}</span> : <span className={css.muted}>0</span>),
    },
    { key: 'ips', header: '来源 IP', align: 'right', render: (r) => r.ips.toLocaleString('zh-CN') },
    { key: 'accounts', header: '账号', align: 'right', hideOnMobile: true, render: (r) => r.accounts.toLocaleString('zh-CN') },
  ]
  return (
    <QueryView query={q} rows={6} isEmpty={(d) => d.families.length === 0 && d.results.length === 0} empty={<Empty bare title="这段时间没有订阅拉取" />}>
      {(d) => (
        <>
          <Table boxed label="按客户端" rows={d.families} rowKey={(r) => r.key} columns={cols(clientFamilyLabel, d.families, '客户端')} />
          <Table boxed label="按返回结果" rows={d.results} rowKey={(r) => r.key} columns={cols(fetchResultLabel, d.results, '返回结果')} />
          <Table boxed label="按订阅类型" rows={d.kinds} rowKey={(r) => r.key} columns={cols(subKindLabel, d.kinds, '订阅类型')} />
        </>
      )}
    </QueryView>
  )
}

/** 操作排行：各类操作的合计，以及操作最多的来源 IP（支付算下单时的真实 IP） */
function ActionRanking({ win }: { win: TraceWindow }) {
  const q = useTraceActions(win)
  const now = new Date()
  const reveal = useTraceReveal()
  const fail = useFailure()
  const [revealed, setRevealed] = useState<Record<string, string>>({})
  const [rule, setRule] = useState<{ token: string; ip: string } | null>(null)
  const [listed, setListed] = useState<Record<string, boolean>>({})
  const onReveal = (token: string) => {
    if (!token) return
    void reveal(token)
      .then((x) => setRevealed((m) => ({ ...m, [token]: x.ip })))
      .catch((e) => fail(e))
  }
  const groupCols: TableColumn<TraceActionGroup>[] = [
    { key: 'group', header: '操作', render: (r) => actionGroupLabel(r.group) },
    { key: 'events', header: '次数', align: 'right', render: (r) => r.events.toLocaleString('zh-CN') },
    { key: 'ips', header: '来源 IP', align: 'right', render: (r) => r.ips.toLocaleString('zh-CN') },
    { key: 'accounts', header: '账号', align: 'right', hideOnMobile: true, render: (r) => r.accounts.toLocaleString('zh-CN') },
  ]
  const ipCols: TableColumn<TraceActionIP>[] = [
    {
      key: 'ip',
      header: 'IP',
      mono: true,
      render: (r) => (
        <>
          {revealed[r.token] ?? r.ip_masked}
          {r.token && !revealed[r.token] && (
            <Button size="sm" variant="text" onClick={() => onReveal(r.token)}>
              显示
            </Button>
          )}
          {r.token && (
            <ListButton listed={listed[r.token]} onClick={() => setRule({ token: r.token, ip: r.ip_masked })} />
          )}
        </>
      ),
    },
    {
      key: 'geo',
      header: '归属地',
      hideOnMobile: true,
      render: (r) => {
        const label = networkLabel(r.network_kind)
        return (
          <span className="tag-end">
            <span>{r.geo || '—'}</span>
            <span>{label ? <Tag tone={r.network_kind === 'datacenter' ? 'warn' : 'neutral'}>{label}</Tag> : null}</span>
          </span>
        )
      },
    },
    {
      key: 'counts',
      header: '各类操作',
      render: (r) =>
        ACTION_GROUPS.filter(([k]) => r.counts[k]).map(([k, label]) => (
          <span key={k} className={css.sub}>
            {label} {r.counts[k]}{' '}
          </span>
        )),
    },
    { key: 'total', header: '合计', align: 'right', render: (r) => r.total.toLocaleString('zh-CN') },
    { key: 'accounts', header: '账号', align: 'right', hideOnMobile: true, render: (r) => r.accounts },
    {
      key: 'last',
      header: '最近出现',
      align: 'right',
      render: (r) => (
        <span className={css.muted} title={relativeTime(r.last, now)}>
          {formatDateTime(r.last)}
        </span>
      ),
    },
  ]
  return (
    <QueryView query={q} rows={6} isEmpty={(d) => d.groups.length === 0 && d.unmatched_payments === 0} empty={<Empty bare title="这段时间没有用户操作" />}>
      {(d) => (
        <>
          <Table boxed label="按操作类型" rows={d.groups} rowKey={(r) => r.group} columns={groupCols} />
          <Table boxed label="操作最多的来源" rows={d.ips} rowKey={(r) => r.token || r.ip_masked + r.last} columns={ipCols} />
          {rule && (
            <TraceRuleDialog
              token={rule.token}
              ipText={rule.ip}
              onClose={() => setRule(null)}
              onDone={() => {
                setListed((m) => ({ ...m, [rule.token]: true }))
                setRule(null)
              }}
            />
          )}
          <p className={css.note}>
            最多列出 200 个 IP
            {d.unmatched_payments > 0 && `；另有 ${d.unmatched_payments.toLocaleString('zh-CN')} 笔支付挂不上下单来源`}
          </p>
        </>
      )}
    </QueryView>
  )
}

function Overview({ overview }: { overview: TraceOverview | undefined }) {
  const o = overview
  const items = o
    ? [
        { label: '独立 IP', value: distinctIpText(o) },
        {
          label: '订阅拉取',
          value: (
            <>
              {o.fetches.toLocaleString('zh-CN')}
              {o.fetch_failures > 0 && <span className={css.sub}>失败 {o.fetch_failures.toLocaleString('zh-CN')}</span>}
            </>
          ),
        },
        {
          label: '登录',
          value: (
            <>
              {o.logins.toLocaleString('zh-CN')}
              {o.login_failures > 0 && <span className={css.sub}>失败 {o.login_failures.toLocaleString('zh-CN')}</span>}
            </>
          ),
        },
        { label: '机房 IP 占比', value: datacenterShare(o) },
      ]
    : undefined

  return (
    <>
      <StatStrip label="溯源概览" items={items} count={4} />
      {o && (
        <section className={css.regions} aria-label="来源地区 Top 5">
          <div className={css.regionsTitle}>来源地区 Top 5</div>
          {o.top_regions.length === 0 ? (
            <p className={css.note}>这段时间没有来源记录</p>
          ) : (
            o.top_regions.map((r) => (
              <div key={r.region} className={css.regionRow}>
                <span className={css.regionName}>{r.region}</span>
                <span className={css.regionMeta}>
                  {r.ips} 个 IP · {r.hits.toLocaleString('zh-CN')} 次
                </span>
              </div>
            ))
          )}
        </section>
      )}
    </>
  )
}
