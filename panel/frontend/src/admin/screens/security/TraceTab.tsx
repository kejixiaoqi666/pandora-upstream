import { useState } from 'react'
import { formatDateTime, relativeTime } from '../../../core/format'
import { href, useHashLocation } from '../../../core/router'
import { Button, Empty, FilterTabs, QueryView, Segmented, StatStrip, Table, Tag, type TableColumn } from '../../../ui'
import { TERM_HINT } from './logic'
import { TraceRuleDialog } from './TraceRuleDialog'
import { useFailure, useRefreshTrace, useTraceAccounts, useTraceActions, useTraceClients, useTraceIPs, useTraceReveal, useTraceSubscribers } from './queries'
import {
  ACTION_GROUPS,
  accountsText,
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
  sortByRegions,
  traceUserLabel,
  TRACE_VIEWS,
  TRACE_WINDOWS,
  type AccSort,
  type SubSort,
  type TraceAccount,
  type TraceClient,
  type TraceIP,
  type TraceOverview,
  type TraceSubscriber,
  type TraceView,
  type TraceWindow,
} from './trace'
import sec from './security.module.css'
import css from './trace.module.css'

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
          <p className={css.note}>客户端按订阅请求的 UA 归类；「链接无效」是没认出令牌的请求（只抽样记录），账号数不含它，也不属于分销或零售。</p>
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
          <>
            {r.geo || '—'}
            {label ? <> <Tag tone={r.network_kind === 'datacenter' ? 'warn' : 'neutral'}>{label}</Tag></> : null}
          </>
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
            只算用户自己的操作（不含管理员与运维）；登录只计成功，登录失败单列；最多列出 200 个 IP；支付按订单号回挂下单时的来源 IP，不用支付商回调的地址。
            {d.unmatched_payments > 0 && `另有 ${d.unmatched_payments.toLocaleString('zh-CN')} 笔成功支付挂不上下单来源（后台或分销代开的订单），无真实来源，不在上表。`}
          </p>
        </>
      )}
    </QueryView>
  )
}

/** IP 行上的「加入名单」；加过的显示「已在名单」（本页状态，刷新后以名单页为准） */
function ListButton({ listed, onClick }: { listed: boolean | undefined; onClick: () => void }) {
  return (
    <Button size="sm" variant="text" onClick={onClick} title={listed ? '这次已加入过，可以再加别的动作或范围' : undefined}>
      {listed ? '已在名单' : '加入名单'}
    </Button>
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

function IPRanking({ query }: { query: ReturnType<typeof useTraceIPs> }) {
  const now = new Date()
  const reveal = useTraceReveal()
  const fail = useFailure()
  const [revealed, setRevealed] = useState<Record<string, string>>({})
  const [open, setOpen] = useState<Record<string, boolean>>({})
  const [pending, setPending] = useState<Record<string, boolean>>({})
  const [rule, setRule] = useState<{ token: string; ip: string } | null>(null)
  const [listed, setListed] = useState<Record<string, boolean>>({})

  const onReveal = (token: string) => {
    if (!token || pending[token]) return
    setPending((m) => ({ ...m, [token]: true }))
    void reveal(token)
      .then((x) => setRevealed((m) => ({ ...m, [token]: x.ip })))
      .catch((e) => fail(e))
      .finally(() => setPending((m) => ({ ...m, [token]: false })))
  }

  const columns: TableColumn<TraceIP>[] = [
    {
      key: 'ip',
      header: 'IP',
      mono: true,
      render: (r) => {
        const token = r.token
        const shown = token && revealed[token] ? revealed[token] : r.ip_masked
        const canReveal = Boolean(token) && !revealed[token]
        return (
          <>
            {shown}
            {canReveal && (
              <Button size="sm" variant="text" disabled={pending[token]} onClick={() => onReveal(token)}>
                显示
              </Button>
            )}
            {token && <ListButton listed={listed[token]} onClick={() => setRule({ token, ip: shown })} />}
          </>
        )
      },
    },
    {
      key: 'geo',
      header: '归属地',
      hideOnMobile: true,
      render: (r) => {
        const label = networkLabel(r.network_kind)
        return (
          <>
            {r.geo || '—'}
            {label ? ' ' : null}
            {label ? <Tag tone={r.network_kind === 'datacenter' ? 'warn' : 'neutral'}>{label}</Tag> : null}
          </>
        )
      },
    },
    {
      key: 'hits',
      header: '次数',
      align: 'right',
      render: (r) => <span title={`拉取 ${r.fetches} · 行为 ${r.events}`}>{r.hits.toLocaleString('zh-CN')}</span>,
    },
    {
      key: 'accounts',
      header: '关联账号',
      align: 'right',
      render: (r) => {
        const expanded = open[r.token]
        if (r.users.length === 0) return accountsText(r)
        return (
          <div>
            <Button size="sm" variant="text" onClick={() => setOpen((m) => ({ ...m, [r.token]: !m[r.token] }))}>
              {accountsText(r)}
            </Button>
            {expanded && (
              <div className={css.userList}>
                {r.users.map((u) => (
                  <a key={u.id} href={href(`/users/list/${u.id}`)}>
                    {traceUserLabel(u)}
                  </a>
                ))}
              </div>
            )}
          </div>
        )
      },
    },
    { key: 'ua_kinds', header: <span className={sec.term} title={TERM_HINT.uaKinds}>UA 种类</span>, align: 'right', hideOnMobile: true, render: (r) => r.ua_kinds },
    {
      key: 'last_seen',
      header: '最近出现',
      align: 'right',
      render: (r) => (
        <span className={css.muted} title={relativeTime(r.last_seen, now)}>
          {formatDateTime(r.last_seen)}
        </span>
      ),
    },
  ]

  return (
    <QueryView
      query={query}
      rows={6}
      isEmpty={(d) => d.ips.length === 0}
      empty={<Empty bare title="这段时间没有访问记录" />}
    >
      {(d) => (
        <>
          <Table
            boxed
            label="IP 访问排行"
            rows={d.ips}
            rowKey={(r) => r.token || r.ip_masked + r.last_seen}
            columns={columns}
          />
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
          <p className={css.note}>最多列出 100 个 IP；IP 默认打码，点「显示」查看完整地址并写入审计；「加入名单」不需要先显示，明文只在服务端用。</p>
        </>
      )}
    </QueryView>
  )
}

function SubscriberRanking({ win }: { win: TraceWindow }) {
  const now = new Date()
  const [sort, setSort] = useState<SubSort | 'regions'>('fetches')
  const serverSort: SubSort = sort === 'regions' ? 'fetches' : sort
  const q = useTraceSubscribers(win, serverSort)

  const onSortChange = (key: string) => {
    if (sort === key) return
    setSort(key as SubSort | 'regions')
  }

  const columns: TableColumn<TraceSubscriber>[] = [
    {
      key: 'user',
      header: '账号',
      render: (r) => (
        <a href={href(`/users/list/${r.user_id}`)}>
          {traceUserLabel({ id: r.user_id, email: r.email, status: r.status })}
        </a>
      ),
    },
    {
      key: 'fetches',
      header: '拉取次数',
      align: 'right',
      sortable: true,
      render: (r) => r.fetches.toLocaleString('zh-CN'),
    },
    { key: 'ips', header: '来源 IP', align: 'right', sortable: true, render: (r) => r.ips },
    {
      key: 'ua_kinds',
      header: '客户端',
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => (
        <span title={r.families.join(' / ')}>
          {r.ua_kinds}
          {r.families.length > 0 && <span className={css.sub}> {r.families.join(' / ')}</span>}
        </span>
      ),
    },
    { key: 'regions', header: '地区数', align: 'right', hideOnMobile: true, sortable: true, render: (r) => r.regions },
    {
      key: 'failures',
      header: '失败',
      align: 'right',
      sortable: true,
      render: (r) =>
        r.failures > 0 ? <span className={css.bad}>{r.failures.toLocaleString('zh-CN')}</span> : <span className={css.muted}>0</span>,
    },
    {
      key: 'last',
      header: '最近拉取',
      align: 'right',
      sortable: true,
      render: (r) => (
        <span className={css.muted} title={relativeTime(r.last_fetch, now)}>
          {formatDateTime(r.last_fetch)}
        </span>
      ),
    },
  ]

  return (
    <QueryView
      query={q}
      rows={6}
      isEmpty={(d) => d.subscribers.length === 0}
      empty={<Empty bare title="这段时间没有订阅拉取" />}
    >
      {(d) => {
        const rows = sort === 'regions' ? sortByRegions(d.subscribers) : d.subscribers
        return (
          <>
            <Table
              boxed
              label="订阅更新排行"
              rows={rows}
              rowKey={(r) => r.user_id}
              sort={{ key: sort, dir: 'desc' }}
              onSortChange={onSortChange}
              columns={columns}
            />
            <p className={css.note}>最多列出 100 个账号；「地区数」只在本页内排序。</p>
          </>
        )
      }}
    </QueryView>
  )
}

function AccountRanking({ win }: { win: TraceWindow }) {
  const now = new Date()
  const [sort, setSort] = useState<AccSort>('linked_ips')
  const q = useTraceAccounts(win, sort)

  const onSortChange = (key: string) => {
    if (sort === key) return
    setSort(key as AccSort)
  }

  const columns: TableColumn<TraceAccount>[] = [
    {
      key: 'user',
      header: '账号',
      render: (r) => (
        <>
          <a href={href(`/users/list/${r.user_id}`)}>
            {traceUserLabel({ id: r.user_id, email: r.email, status: r.status })}
          </a>
          {/* 手机上收起了关联 IP 与登录次数两列（四列时账号列只剩一个字宽），挪到账号下一行 */}
          <span className={`${css.muted} m-only`}>
            关联 IP {r.linked_ips} · 登录 {r.logins.toLocaleString('zh-CN')} 次
          </span>
        </>
      ),
    },
    {
      key: 'linked_ips',
      header: <span className={sec.term} title={TERM_HINT.linkedIps}>关联 IP</span>,
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => r.linked_ips,
    },
    {
      key: 'logins',
      header: '登录次数',
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => r.logins.toLocaleString('zh-CN'),
    },
    { key: 'login_ips', header: '登录 IP', align: 'right', hideOnMobile: true, sortable: true, render: (r) => r.login_ips },
    { key: 'fetch_ips', header: '拉取 IP', align: 'right', hideOnMobile: true, sortable: true, render: (r) => r.fetch_ips },
    {
      key: 'shared_ips',
      header: <span className={sec.term} title={TERM_HINT.sharedIps}>与他人共用 IP</span>,
      align: 'right',
      sortable: true,
      render: (r) => (r.shared_ips > 0 ? <span className={css.warn}>{r.shared_ips}</span> : r.shared_ips),
    },
    { key: 'ua_kinds', header: <span className={sec.term} title={TERM_HINT.uaKinds}>UA 种类</span>, align: 'right', hideOnMobile: true, sortable: true, render: (r) => r.ua_kinds },
    {
      key: 'datacenter_hits',
      header: <span className={sec.term} title={TERM_HINT.datacenterHits}>机房命中</span>,
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => (r.datacenter_hits > 0 ? <span className={css.warn}>{r.datacenter_hits}</span> : r.datacenter_hits),
    },
    {
      key: 'last_seen',
      header: '最近出现',
      align: 'right',
      hideOnMobile: true,
      render: (r) => (
        <span className={css.muted} title={formatDateTime(r.last_seen)}>
          {relativeTime(r.last_seen, now)}
        </span>
      ),
    },
  ]

  return (
    <QueryView
      query={q}
      rows={6}
      isEmpty={(d) => d.accounts.length === 0}
      empty={<Empty bare title="这段时间没有账号活动" />}
    >
      {(d) => (
        <>
          <Table
            boxed
            label="账号综合排行"
            rows={d.accounts}
            rowKey={(r) => r.user_id}
            sort={{ key: sort, dir: 'desc' }}
            onSortChange={onSortChange}
            columns={columns}
          />
          <p className={css.note}>关联 IP = 行为 IP 与拉取 IP 合并去重；最多列出 100 个账号。</p>
        </>
      )}
    </QueryView>
  )
}
