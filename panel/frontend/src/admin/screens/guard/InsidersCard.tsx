import { useState } from 'react'
import { Card, EmptyValue, FilterTabs, Pager, QueryView, SearchField, Table, Tag, Time, Toolbar, Truncate, type TableColumn } from '../../../ui'
import { useGuardInsiders } from './queries'
import type { GuardInsider } from './schemas'
import css from './guard.module.css'

const PAGE = 50
const KIND_ITEMS = [
  { value: '', label: '全部' },
  { value: 'email', label: '邮箱' },
  { value: 'ip', label: 'IP' },
]

/** 内鬼名单：内鬼邮箱与内鬼 IP 的独立记录，只存、可查；不拦登录注册、不进防御判定，也没有删除 */
export function InsidersCard() {
  const [kind, setKind] = useState('')
  const [q, setQ] = useState('')
  const [offset, setOffset] = useState(0)
  const list = useGuardInsiders({ ...(kind ? { kind } : {}), ...(q.trim() ? { q: q.trim() } : {}), limit: PAGE, offset })
  const columns: TableColumn<GuardInsider>[] = [
    { key: 'value', header: '内容', render: (r) => <Truncate text={r.value} className={`${css.clip} ${css.mono}`} /> },
    { key: 'kind', header: '类型', width: '72px', render: (r) => <Tag tone="neutral">{r.kind === 'email' ? '邮箱' : 'IP'}</Tag> },
    { key: 'label', header: '来源标签', width: '150px', hideOnMobile: true, render: (r) => <span className={css.muted}>{r.label || <EmptyValue />}</span> },
    { key: 'note', header: '备注', hideOnMobile: true, render: (r) => (r.note ? <Truncate text={r.note} className={`${css.clip} ${css.muted}`} /> : <EmptyValue />) },
    { key: 'at', header: '记录时间', width: '168px', hideOnMobile: true, render: (r) => <Time at={r.created_at} variant="absolute" className={css.time} /> },
  ]
  return (
    <div className={css.stack}>
      <Toolbar>
        <SearchField aria-label="搜索内鬼名单" placeholder="邮箱、IP 或标签" value={q} onChange={(next) => { setQ(next); setOffset(0) }} />
        <FilterTabs label="按类型筛选" items={KIND_ITEMS} value={kind} onChange={(next) => { setKind(next); setOffset(0) }} />
      </Toolbar>
      <Card flush>
        <QueryView query={list} rows={4} isEmpty={(d) => d.insiders.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>{q || kind ? '没有符合条件的记录。' : '还没有记录。'}</span></p>}>
          {(d) => (
            <Table<GuardInsider>
              label="内鬼名单"
              columns={columns}
              rows={d.insiders}
              rowKey={(r) => r.id}
              footer={d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>邮箱 {d.emails} 个 · IP {d.ips} 个 · 只记录，不拦截，不能删除</span>}
            />
          )}
        </QueryView>
      </Card>
    </div>
  )
}
