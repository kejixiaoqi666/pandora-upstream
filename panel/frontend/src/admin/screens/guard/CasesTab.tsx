import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Drawer, FilterTabs, Pager, QueryView, Select, Table, Tag, TextArea, useToast, type TableColumn } from '../../../ui'
import { Callout } from '../../kit'
import { useCaseDetail, useCaseDiff, useCases } from './behaviorQueries'
import { caseSchema, snapshotSchema, type GuardCase } from './behaviorSchemas'
import { CASE_STATUS, diffValue, evidenceText } from './behaviorLogic'
import { ProfileDrawer, type ProfileTarget } from './ProfileDrawer'
import { useFailure, useIntentKey, useInvalidateGuard } from './queries'
import css from './guard.module.css'

const PAGE = 30
type Filter = 'open' | 'all'
const STATUS_TONE: Record<string, 'warn' | 'danger' | 'ok' | 'neutral'> = { open: 'warn', confirmed: 'danger', false_positive: 'ok', closed: 'neutral' }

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
          {c.title || '未命名案件'}
        </button>
      ),
    },
    { key: 'email', header: '账号', hideOnMobile: true, render: (c) => <span className={css.muted}>{c.email}</span> },
    { key: 'status', header: '状态', width: '90px', render: (c) => <Tag tone={STATUS_TONE[c.status] ?? 'neutral'}>{CASE_STATUS[c.status] ?? c.status}</Tag> },
    { key: 'snaps', header: '快照', width: '70px', hideOnMobile: true, render: (c) => c.snapshots },
    { key: 'at', header: '更新', width: '168px', hideOnMobile: true, render: (c) => <span className={css.time}>{formatDateTime(c.updated_at)}</span> },
  ]
  return (
    <div className={css.stack}>
      <Callout>案件从「行为判定」或溯源里的账号画像立案。快照一旦存下就不能改，两份快照可以对比前后差别；停用账号是真停用（会吊销会话）。</Callout>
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
    <Drawer open={id !== null} onClose={onClose} title={c ? c.title || '未命名案件' : '案件'} subtitle={c ? `${c.email} · ${CASE_STATUS[c.status] ?? c.status}` : undefined} width={600}>
      <QueryView query={detail} rows={4} isEmpty={() => false} empty={null}>
        {(d) => <CaseBody key={`${d.case.id}:${d.case.revision}`} d={d} onProfile={() => setProfile({ kind: 'account', key: d.case.user_id })} />}
      </QueryView>
      <ProfileDrawer start={profile} onClose={() => setProfile(null)} />
    </Drawer>
  )
}

function CaseBody({ d, onProfile }: { d: NonNullable<ReturnType<typeof useCaseDetail>['data']>; onProfile: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const c = d.case
  const [note, setNote] = useState(c.note)
  const [status, setStatus] = useState(c.status)
  const [a, setA] = useState<string | null>(null)
  const [b, setB] = useState<string | null>(null)
  const [suspending, setSuspending] = useState(false)
  const [reason, setReason] = useState('')
  // 四个写操作各一把幂等键：互不挤占槽位
  const saveIntent = useIntentKey()
  const snapIntent = useIntentKey()
  const suspendIntent = useIntentKey()
  const restoreIntent = useIntentKey()

  const save = useMutation({
    mutationFn: () => {
      const body = { revision: c.revision, note, status }
      return api.request(`v1/guard/cases/${c.id}`, caseSchema, { method: 'PATCH', body, idempotencyKey: saveIntent.keyFor([c.id, body]) })
    },
    onSuccess: () => {
      saveIntent.reset()
      toast('案件已保存')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: saveIntent }),
  })
  const snap = useMutation({
    mutationFn: () => api.post(`v1/guard/cases/${c.id}/snapshots`, snapshotSchema, { idempotencyKey: snapIntent.keyFor(c.id) }),
    onSuccess: () => {
      snapIntent.reset()
      toast('已存下一份快照')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: snapIntent }),
  })
  const suspend = useMutation({
    mutationFn: () => {
      const body = { reason }
      return api.post(`v1/guard/cases/${c.id}/suspend`, noContent, { body, idempotencyKey: suspendIntent.keyFor([c.id, body]) })
    },
    onSuccess: () => {
      suspendIntent.reset()
      toast('账号已停用')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: suspendIntent }),
  })
  const restore = useMutation({
    mutationFn: () => api.post(`v1/guard/cases/${c.id}/restore`, noContent, { idempotencyKey: restoreIntent.keyFor(c.id) }),
    onSuccess: () => {
      restoreIntent.reset()
      toast('账号已恢复')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: restoreIntent }),
  })
  const diff = useCaseDiff(c.id, a, b)
  const options = d.snapshots.map((s) => ({ value: s.id, label: formatDateTime(s.taken_at) }))

  return (
    <div className={css.stack}>
      <Card
        title="处理"
        footer={
          <>
            <Button size="sm" onClick={onProfile}>看账号画像</Button>
            <Button size="sm" busy={restore.isPending} onClick={() => restore.mutate()}>恢复账号</Button>
            <Button size="sm" variant="danger" onClick={() => setSuspending(true)}>停用账号</Button>
            <Button size="sm" variant="primary" busy={save.isPending} onClick={() => save.mutate()}>保存</Button>
          </>
        }
      >
        <div className={css.form}>
          <Select
            label="状态"
            value={status}
            onChange={(e) => setStatus(e.target.value)}
            options={Object.entries(CASE_STATUS).map(([value, label]) => ({ value, label }))}
          />
          <TextArea label="备注" rows={4} value={note} onChange={(e) => setNote(e.target.value)} />
        </div>
      </Card>
      <Card title="证据快照" subtitle="每份都带 SHA-256，存下后不可改" extra={<Button size="sm" busy={snap.isPending} onClick={() => snap.mutate()}>存一份快照</Button>} flush>
        <Table<(typeof d.snapshots)[number]>
          label="快照"
          rows={d.snapshots}
          rowKey={(s) => s.id}
          columns={[
            { key: 'at', header: '时间', width: '168px', render: (s) => <span className={css.time}>{formatDateTime(s.taken_at)}</span> },
            { key: 'sha', header: 'SHA-256', render: (s) => <span className={`${css.mono} ${css.ellipsis}`}>{s.sha256.slice(0, 16)}…{s.intact ? '' : '（校验不通过）'}</span> },
            { key: 'ev', header: '内容', hideOnMobile: true, render: (s) => <span className={`${css.faint} ${css.ellipsis}`}>{evidenceText(s.evidence)}</span> },
          ]}
        />
      </Card>
      {options.length >= 2 && (
        <Card title="对比两份快照" subtitle="左边旧、右边新">
          <div className={css.formRow}>
            <Select label="旧" emptyOption="选一份" options={options} value={a ?? ''} onChange={(e) => setA(e.target.value || null)} />
            <Select label="新" emptyOption="选一份" options={options} value={b ?? ''} onChange={(e) => setB(e.target.value || null)} />
          </div>
          {diff.data &&
            (diff.data.changes.length === 0 ? (
              <p className={css.faint}>两份快照没有差别。</p>
            ) : (
              <ul className={css.faint}>
                {diff.data.changes.map((x) => (
                  <li key={x.path}>
                    <span className={css.mono}>{x.path}</span>：{diffValue(x.from)} → {diffValue(x.to)}
                  </li>
                ))}
              </ul>
            ))}
        </Card>
      )}
      <ConfirmModal
        open={suspending}
        title="停用这个账号？"
        body={
          <TextArea label="原因（选填，写进审计）" rows={3} value={reason} onChange={(e) => setReason(e.target.value)} />
        }
        confirmLabel="停用"
        tone="danger"
        onConfirm={async () => {
          setSuspending(false)
          await suspend.mutateAsync().catch(() => undefined)
        }}
        onCancel={() => setSuspending(false)}
      />
    </div>
  )
}
