import { useState } from 'react'
import { Card, Drawer, FilterTabs, Pager, QueryView, Table, Tag, Time, type TableColumn } from '../../../ui'
import { useCaseDetail, useCases } from './behavior-queries'
import type { GuardCase } from './behavior-schemas'
import { CASE_STATUS, caseTitle } from './behavior-logic'
import { CasePanel } from './CasePanel'
import { AccountLink } from '../../kit'
import { ProfileDrawer, type ProfileTarget } from './ProfileDrawer'
import css from './guard.module.css'

const PAGE = 30
type Filter = 'open' | 'all'
const STATUS_TONE: Record<string, 'warn' | 'danger' | 'neutral'> = { open: 'warn', confirmed: 'danger', false_positive: 'neutral', closed: 'neutral' }

/** 案件：把一个可疑账号的证据存档（每份快照带 SHA-256，事后不能改），对比前后变化，在这里停用或恢复账号 */
export function CasesTab() {
  const [filter, setFilter] = useState<Filter>('open')
  const [offset, setOffset] = useState(0)
  const [openId, setOpenId] = useState<string | null>(null)
  const list = useCases({ ...(filter === 'open' ? { status: 'open' } : {}), limit: PAGE, offset })
  const columns: TableColumn<GuardCase>[] = [
    {
      key: 'title',
      header: '案件',
      render: (c) => (
        <button type="button" className={css.link} onClick={() => setOpenId(c.id)}>
          {caseTitle(c)}
        </button>
      ),
    },
    { key: 'email', header: '账号', hideOnMobile: true, render: (c) => <AccountLink id={c.user_id} email={c.email} className={css.muted} /> },
    { key: 'status', header: '状态', width: '90px', render: (c) => <Tag tone={STATUS_TONE[c.status] ?? 'neutral'}>{CASE_STATUS[c.status] ?? c.status}</Tag> },
    { key: 'snaps', header: '快照', width: '70px', hideOnMobile: true, render: (c) => c.snapshots },
    { key: 'at', header: '更新', width: '168px', hideOnMobile: true, render: (c) => <Time at={c.updated_at} variant="absolute" className={css.time} /> },
  ]
  return (
    <div className={css.stack}>
      <FilterTabs<Filter>
        label="按状态筛选"
        value={filter}
        onChange={(f) => {
          setFilter(f)
          setOffset(0)
        }}
        items={[
          { value: 'open', label: '处理中' },
          { value: 'all', label: '全部' },
        ]}
      />
      <Card flush>
        <QueryView query={list} rows={5} isEmpty={(d) => d.cases.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>还没有案件。</span></p>}>
          {(d) => (
            <Table<GuardCase>
              label="案件"
              columns={columns}
              rows={d.cases}
              rowKey={(c) => c.id}
              footer={d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {d.total} 个</span>}
            />
          )}
        </QueryView>
      </Card>
      <CaseDrawer id={openId} onClose={() => setOpenId(null)} />
    </div>
  )
}

function CaseDrawer({ id, onClose }: { id: string | null; onClose: () => void }) {
  const detail = useCaseDetail(id)
  const [profile, setProfile] = useState<ProfileTarget | null>(null)
  const c = detail.data?.case
  return (
    <Drawer open={id !== null} onClose={onClose} title={c ? caseTitle(c) : '案件'} subtitle={c ? `${c.email} · ${CASE_STATUS[c.status] ?? c.status}` : undefined} width={600}>
      <CasePanel id={id} onProfile={(userId) => setProfile({ kind: 'account', key: userId })} />
      <ProfileDrawer start={profile} onClose={() => setProfile(null)} />
    </Drawer>
  )
}
