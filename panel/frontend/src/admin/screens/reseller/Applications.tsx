import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, FilterTabs, Modal, Pager, QueryView, Table, Tag, TextArea, useToast } from '../../../ui'
import { PageCount } from '../../kit'
import { formatDateTime } from '../marketing/logic'
import { PAGE, useApplications, useFailure, useInvalidateReseller, type Application } from './api'
import { APPLICATION_STATUS, parseFilter, rejectReasonProblem } from './logic'
import css from './reseller.module.css'

const STATUSES = ['pending', 'approved', 'rejected'] as const
type Filter = (typeof STATUSES)[number] | ''

export function Applications() {
  const loc = useHashLocation()
  // 缺省看待审核；`?status=all` 看全部
  const raw = loc.query.get('status')
  const filter: Filter = raw === 'all' ? '' : raw === null ? 'pending' : parseFilter(raw, STATUSES)
  const [offset, setOffset] = useState(0)
  const list = useApplications(filter, offset)
  const [approving, setApproving] = useState<Application | null>(null)
  const [rejecting, setRejecting] = useState<Application | null>(null)

  const pick = (next: Filter) => {
    setOffset(0)
    navigate('/reseller/applications', { query: next === 'pending' ? undefined : { status: next || 'all' }, replace: true })
  }

  return (
    <div className={css.stack}>
      {list.data && <PageCount value={list.data.pending} />}
      <FilterTabs<Filter>
        label="按状态筛选"
        value={filter}
        onChange={pick}
        items={[
          { value: 'pending', label: '待审核', count: list.data?.pending },
          { value: 'approved', label: '已通过' },
          { value: 'rejected', label: '已驳回' },
          { value: '', label: '全部' },
        ]}
      />
      <QueryView query={list} empty={null}>
        {(data) => (
          <Table<Application>
            label="分销申请"
            boxed
            fixedLayout
            rows={data.items}
            rowKey={(a) => a.id}
            empty={<div className={css.empty}>{filter === 'pending' ? '没有待审核的申请' : '没有申请'}</div>}
            columns={[
              {
                key: 'user',
                header: '申请人',
                width: '26%',
                render: (a) => (
                  <span className={css.cell}>
                    <a className={css.main} href={href(`/users/list/${a.user_id}`)} title={a.email}>
                      {a.email || '已注销的用户'}
                    </a>
                    <span className={css.sub}>联系方式：{a.contact}</span>
                    <span className={`${css.sub} m-only`}>{formatDateTime(a.created_at)}</span>
                  </span>
                ),
              },
              {
                key: 'channel',
                header: '销售渠道 · 预计销量',
                render: (a) => (
                  <span className={css.cell}>
                    <span className={css.clip} title={a.channel}>
                      {a.channel || '没填销售渠道'}
                    </span>
                    {a.expected_volume && <span className={css.sub}>预计：{a.expected_volume}</span>}
                    {a.status === 'rejected' && a.reject_reason && <span className={css.sub}>驳回原因：{a.reject_reason}</span>}
                  </span>
                ),
              },
              { key: 'at', header: '提交时间', width: '120px', hideOnMobile: true, render: (a) => formatDateTime(a.created_at) },
              {
                key: 'status',
                header: '状态',
                width: '84px',
                render: (a) => <Tag tone={APPLICATION_STATUS[a.status].tone}>{APPLICATION_STATUS[a.status].label}</Tag>,
              },
              {
                key: 'actions',
                header: '',
                width: '150px',
                align: 'right',
                render: (a) =>
                  a.status === 'pending' ? (
                    <span className={css.acts}>
                      <Button size="sm" variant="primary" onClick={() => setApproving(a)}>
                        通过
                      </Button>
                      <Button size="sm" onClick={() => setRejecting(a)}>
                        驳回
                      </Button>
                    </span>
                  ) : null,
              },
            ]}
            footer={data.total > PAGE ? <Pager inline total={data.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span>共 {data.total} 条</span>}
          />
        )}
      </QueryView>
      <ApproveDialog application={approving} onClose={() => setApproving(null)} />
      <RejectDialog application={rejecting} onClose={() => setRejecting(null)} />
    </div>
  )
}

function ApproveDialog({ application, onClose }: { application: Application | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const onConfirm = async () => {
    if (!application) return
    try {
      await api.post(`v1/reseller/applications/${application.id}/approve`, z.undefined())
      toast(`已通过 ${application.email}，对方刷新分销中心就能开订阅`)
    } catch (e) {
      fail(e)
    } finally {
      void invalidate()
      onClose()
    }
  }
  return (
    <ConfirmModal
      open={application !== null}
      title="通过这条分销申请？"
      body={
        application
          ? `${application.email} 将成为分销商：可以用余额按统一折扣批量开订阅、续费、销毁退款。以后可以在「分销商」里单独设折扣或暂停。`
          : null
      }
      confirmLabel="通过"
      onConfirm={onConfirm}
      onCancel={onClose}
    />
  )
}

function RejectDialog({ application, onClose }: { application: Application | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [reason, setReason] = useState('')
  const [error, setError] = useState<string | undefined>()
  const close = () => {
    setReason('')
    setError(undefined)
    onClose()
  }
  const reject = useMutation({
    mutationFn: () => api.post(`v1/reseller/applications/${application!.id}/reject`, z.undefined(), { body: { reason: reason.trim() } }),
    onSuccess: () => {
      toast('已驳回')
      void invalidate()
      close()
    },
    onError: (e) => {
      if (!fail(e, (f) => setError(f.reason))) close()
      void invalidate()
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const problem = rejectReasonProblem(reason)
    if (problem) return setError(problem)
    reject.mutate()
  }
  return (
    <Modal
      open={application !== null}
      onClose={close}
      dismissible={!reject.isPending}
      title="驳回这条分销申请？"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={reject.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="danger" type="submit" form="reseller-reject" busy={reject.isPending}>
            驳回
          </Button>
        </>
      }
    >
      {application && (
        <form id="reseller-reject" className={css.stack} onSubmit={submit} noValidate>
          <div className={css.muted}>驳回后对方可以重新申请。</div>
          <TextArea
            label="驳回原因（选填）"
            rows={3}
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            error={error}
            data-autofocus=""
            hint="对方在分销中心看得到，最多 200 字"
          />
        </form>
      )}
    </Modal>
  )
}
