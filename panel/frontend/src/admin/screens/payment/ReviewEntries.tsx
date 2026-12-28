import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { formatDateTime, formatMoney } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, Modal, Money, QueryView, Table, Tag, TextArea, useToast, type TableColumn } from '../../../ui'
import local from './Commission.module.css'
import { approveReasonError, freezeLabel, freezeShort, reviewTag, voidReasonError } from './commission-model'
import type { FieldErrors } from '../marketing/logic'
import css from '../marketing/marketing.module.css'
import { useFailure, useInvalidateMarketing, useReviewEntries } from '../marketing/queries'
import { entryReviewResponse, type ReviewEntry } from '../marketing/schemas'

type Dialog = { kind: 'approve' | 'void'; entry: ReviewEntry } | null

export function ReviewEntries() {
  const q = useReviewEntries()
  const [dialog, setDialog] = useState<Dialog>(null)
  const flat = q.data?.pages.flatMap((p) => p.entries)
  const query = { ...q, data: flat }

  return (
    <>
      <QueryView
        query={query}
        empty={<Empty bare title="没有待复核的佣金" />}
      >
        {(rows) => (
          <>
            <Table label="待复核佣金" boxed fixedLayout rows={rows} rowKey={(e) => e.id} columns={reviewColumns(setDialog)} />
            {q.hasNextPage && (
              <div className={local.more}>
                <Button size="xs" busy={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
                  加载更多
                </Button>
              </div>
            )}
          </>
        )}
      </QueryView>
      <ApproveDialog entry={dialog?.kind === 'approve' ? dialog.entry : null} onClose={() => setDialog(null)} />
      <VoidDialog entry={dialog?.kind === 'void' ? dialog.entry : null} onClose={() => setDialog(null)} />
    </>
  )
}

function ReasonTag({ entry: e }: { entry: ReviewEntry }) {
  return (
    <Tag tone="warn" title={e.review_reason}>
      {reviewTag(e.review_source)}
    </Tag>
  )
}

// 复核原因单独一列，各行位置固定（12-06 xiaobai：跟在长短不一的邮箱后面，各行位置不一）；完整原因悬停看，邮箱过长折行不截断
function reviewColumns(onDialog: (d: Dialog) => void): TableColumn<ReviewEntry>[] {
  const actions = (e: ReviewEntry) => (
    <span className={local.acts}>
      {e.review_source !== 'account_deleted' && e.review_source !== 'order_refunded' && (
        <Button size="sm" onClick={() => onDialog({ kind: 'approve', entry: e })}>
          通过
        </Button>
      )}
      {/* 作废的后果在确认框里说；行上和「通过」同一种按钮，不再比「通过」更抢眼 */}
      <Button size="sm" onClick={() => onDialog({ kind: 'void', entry: e })}>
        作废
      </Button>
    </span>
  )
  return [
    {
      key: 'who',
      header: '推荐人 ← 购买人',
      render: (e) => {
        const freeze = freezeShort(e, new Date())
        return (
          <>
            <span className={local.wrap}>{`${e.referrer_email} ← ${e.referee_email}`}</span>
            <div className={local.sub}>{`订单 ${e.order_no} · ${formatDateTime(e.created_at)}${freeze ? ` · ${freeze}` : ''}`}</div>
            <div className={`${local.sub} m-only`}>{actions(e)}</div>
          </>
        )
      },
    },
    { key: 'reason', header: '复核原因', width: '136px', hideOnMobile: true, render: (e) => <ReasonTag entry={e} /> },
    {
      key: 'amount',
      header: '金额',
      width: '128px',
      align: 'right',
      render: (e) => (
        <>
          <Money minor={e.amount} className={local.amount} />
          <div className={`${local.sub} m-only`}>
            <ReasonTag entry={e} />
          </div>
        </>
      ),
    },
    { key: 'acts', header: '', width: '148px', align: 'right', hideOnMobile: true, render: actions },
  ]
}

// 通过后冻结期已过的条目一小时内就进可提现，之后不能再作废：先确认一次，可选填通过原因（只进审计）
function ApproveDialog({ entry, onClose }: { entry: ReviewEntry | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<FieldErrors>({})
  const close = () => {
    setReason('')
    setErrors({})
    onClose()
  }
  const approve = useMutation({
    mutationFn: (body: { action: 'approve'; reason?: string }) => api.post(`v1/commission/entries/${entry!.id}/review`, entryReviewResponse, { body }),
    onSuccess: () => {
      toast(entry?.review_source === 'underfunded' ? '已通过；待结科目余额不足时解冻仍会失败，请核对账本' : '已通过，冻结期满后自动解冻')
      void invalidate()
      close()
    },
    onError: (error) => {
      if (!fail(error, setErrors)) close()
      void invalidate()
    },
  })
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const msg = approveReasonError(reason)
    if (msg) return setErrors({ reason: msg })
    const trimmed = reason.trim()
    approve.mutate(trimmed ? { action: 'approve', reason: trimmed } : { action: 'approve' })
  }
  return (
    <Modal
      open={entry !== null}
      onClose={close}
      dismissible={!approve.isPending}
      title="通过这笔佣金？"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={approve.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="primary" type="submit" form="commission-approve" busy={approve.isPending}>
            通过
          </Button>
        </>
      }
    >
      {entry && (
        <form id="commission-approve" className={css.stack} onSubmit={submit} noValidate>
          <div className={css.muted}>
            {entry.referrer_email} 的佣金 {formatMoney(entry.amount)}（订单 {entry.order_no}）。复核原因：{entry.review_reason}
          </div>
          <div className={css.muted}>
            {freezeLabel(entry, new Date())}
            {entry.review_source === 'underfunded' ? '。' : '。解冻后进入可提现，之后不能再作废。'}
          </div>
          <TextArea
            label="通过原因（选填）"
            rows={2}
            value={reason}
            onChange={(ev) => setReason(ev.target.value)}
            error={errors.reason}
            data-autofocus=""
            placeholder="如：已核实为同一家庭的不同用户"
          />
        </form>
      )}
    </Modal>
  )
}

function VoidDialog({ entry, onClose }: { entry: ReviewEntry | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<FieldErrors>({})
  const close = () => {
    setReason('')
    setErrors({})
    onClose()
  }
  const voidMut = useMutation({
    mutationFn: () =>
      api.post(`v1/commission/entries/${entry!.id}/review`, entryReviewResponse, { body: { action: 'void', reason: reason.trim() } }),
    onSuccess: () => {
      toast('已作废，佣金已冲回')
      void invalidate()
      close()
    },
    onError: (error) => {
      if (!fail(error, setErrors)) close()
      void invalidate()
    },
  })
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const msg = voidReasonError(reason)
    if (msg) return setErrors({ reason: msg })
    voidMut.mutate()
  }
  return (
    <Modal
      open={entry !== null}
      onClose={close}
      dismissible={!voidMut.isPending}
      title="作废这笔佣金？"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={voidMut.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="danger" type="submit" form="commission-void" busy={voidMut.isPending}>
            作废
          </Button>
        </>
      }
    >
      {entry && (
        <form id="commission-void" className={css.stack} onSubmit={submit} noValidate>
          <div className={css.muted}>
            {entry.referrer_email} 的佣金 {formatMoney(entry.amount)}（订单 {entry.order_no}）。作废后这笔佣金从推荐人的待结佣金冲回平台收入，不能撤销。
          </div>
          <TextArea
            label="作废原因"
            rows={3}
            value={reason}
            onChange={(ev) => setReason(ev.target.value)}
            error={errors.reason}
            data-autofocus=""
            hint="至少 5 个字"
            placeholder="如：与被邀请人同一来源，判定为自邀刷单"
          />
        </form>
      )}
    </Modal>
  )
}
