// 溯源的 IP、订阅者、账号三张排行（从 TraceTab.tsx 拆出）

import { useState, type Key } from 'react'
import { formatCount } from '../../../core/format'
import { href } from '../../../core/router'
import { Button, Empty, EmptyValue, QueryView, Table, Tag, Time, type TableColumn } from '../../../ui'
import { TERM_HINT } from './logic'
import { TraceRuleDialog } from './TraceRuleDialog'
import { useFailure, useTraceAccounts, useTraceIPs, useTraceReveal, useTraceSubscribers } from './queries'
import {
  accountsText,
  networkLabel,
  sortByRegions,
  traceUserLabel,
  type AccSort,
  type SubSort,
  type TraceAccount,
  type TraceIP,
  type TraceSubscriber,
  type TraceWindow,
} from './trace'
import sec from './security.module.css'
import css from './trace.module.css'

/** IP 行上的「加入名单」；加过的显示「已在名单」（本页状态，刷新后以名单页为准） */
export function ListButton({ listed, onClick }: { listed: boolean | undefined; onClick: () => void }) {
  return (
    <Button size="sm" variant="text" onClick={onClick} title={listed ? '这次已加入过，可以再加别的动作或范围' : undefined}>
      {listed ? '已在名单' : '加入名单'}
    </Button>
  )
}

const ipKey = (r: TraceIP) => r.token || r.ip_masked + r.last_seen

export function IPRanking({ query }: { query: ReturnType<typeof useTraceIPs> }) {
  const reveal = useTraceReveal()
  const fail = useFailure()
  const [revealed, setRevealed] = useState<Record<string, string>>({})
  const [open, setOpen] = useState<ReadonlySet<Key>>(() => new Set())
  const toggleOpen = (key: string) =>
    setOpen((prev) => {
      const next = new Set(prev)
      if (!next.delete(key)) next.add(key)
      return next
    })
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
          <span className="tag-end">
            <span>{r.geo || <EmptyValue />}</span>
            <span>{label ? <Tag tone={r.network_kind === 'datacenter' ? 'warn' : 'neutral'}>{label}</Tag> : null}</span>
          </span>
        )
      },
    },
    {
      key: 'hits',
      header: '次数',
      align: 'right',
      render: (r) => <span title={`拉取 ${formatCount(r.fetches)} · 行为 ${formatCount(r.events)}`}>{formatCount(r.hits)}</span>,
    },
    {
      key: 'accounts',
      header: '关联账号',
      align: 'right',
      render: (r) => {
        if (r.users.length === 0) return accountsText(r)
        return (
          <Button size="sm" variant="text" aria-expanded={open.has(ipKey(r))} onClick={() => toggleOpen(ipKey(r))}>
            {accountsText(r)}
          </Button>
        )
      },
    },
    { key: 'ua_kinds', header: <span className={sec.term} title={TERM_HINT.uaKinds}>UA 种类</span>, align: 'right', hideOnMobile: true, render: (r) => r.ua_kinds },
    {
      key: 'last_seen',
      header: '最近出现',
      align: 'right',
      render: (r) => (
        <Time at={r.last_seen} className={css.muted} />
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
            rowKey={ipKey}
            columns={columns}
            expanded={{
              keys: open,
              render: (r) => (
                <div className={css.userList}>
                  {r.users.map((u) => (
                    <a key={u.id} href={href(`/users/list/${u.id}`)}>
                      {traceUserLabel(u)}
                    </a>
                  ))}
                </div>
              ),
            }}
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
          <p className={css.note}>最多列出 100 个 IP</p>
        </>
      )}
    </QueryView>
  )
}

export function SubscriberRanking({ win }: { win: TraceWindow }) {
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
      render: (r) => formatCount(r.fetches),
    },
    { key: 'ips', header: '来源 IP', align: 'right', sortable: true, render: (r) => formatCount(r.ips) },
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
        r.failures > 0 ? <span className={css.bad}>{formatCount(r.failures)}</span> : <span className={css.muted}>0</span>,
    },
    {
      key: 'last',
      header: '最近拉取',
      align: 'right',
      sortable: true,
      render: (r) => (
        <Time at={r.last_fetch} className={css.muted} />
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
            <p className={css.note}>最多列出 100 个账号</p>
          </>
        )
      }}
    </QueryView>
  )
}

export function AccountRanking({ win }: { win: TraceWindow }) {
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
            关联 IP {formatCount(r.linked_ips)} · 登录 {formatCount(r.logins)} 次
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
      render: (r) => formatCount(r.linked_ips),
    },
    {
      key: 'logins',
      header: '登录次数',
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => formatCount(r.logins),
    },
    { key: 'login_ips', header: '登录 IP', align: 'right', hideOnMobile: true, sortable: true, render: (r) => formatCount(r.login_ips) },
    { key: 'fetch_ips', header: '拉取 IP', align: 'right', hideOnMobile: true, sortable: true, render: (r) => formatCount(r.fetch_ips) },
    {
      key: 'shared_ips',
      header: <span className={sec.term} title={TERM_HINT.sharedIps}>与他人共用 IP</span>,
      align: 'right',
      sortable: true,
      render: (r) => (r.shared_ips > 0 ? <span className={css.warn}>{formatCount(r.shared_ips)}</span> : 0),
    },
    { key: 'ua_kinds', header: <span className={sec.term} title={TERM_HINT.uaKinds}>UA 种类</span>, align: 'right', hideOnMobile: true, sortable: true, render: (r) => r.ua_kinds },
    {
      key: 'datacenter_hits',
      header: <span className={sec.term} title={TERM_HINT.datacenterHits}>机房命中</span>,
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (r) => (r.datacenter_hits > 0 ? <span className={css.warn}>{formatCount(r.datacenter_hits)}</span> : 0),
    },
    {
      key: 'last_seen',
      header: '最近出现',
      align: 'right',
      hideOnMobile: true,
      render: (r) => (
        <Time at={r.last_seen} className={css.muted} />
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
          <p className={css.note}>最多列出 100 个账号</p>
        </>
      )}
    </QueryView>
  )
}
