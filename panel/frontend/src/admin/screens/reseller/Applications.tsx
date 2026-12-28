import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { formatDateTime } from '../../../core/format'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, EmptyValue, FilterTabs, Input, Modal, Pager, QueryView, Table, Tag, TextArea, Time, Truncate, useToast } from '../../../ui'
import { KvList, KvRow } from '../../kit'
import { PAGE, useApplications, useFailure, useInvalidateReseller, useResellerSettings, type Application } from './queries'
import { APPLICATION_STATUS, aboveUnified, aboveUnifiedText, approveBody, discountText, parseFilter, rejectReasonProblem, unifiedFromConflict, type ApproveBody } from './logic'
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
  const [viewing, setViewing] = useState<Application | null>(null)

  const pick = (next: Filter) => {
    setOffset(0)
    navigate('/reseller/applications', { query: next === 'pending' ? undefined : { status: next || 'all' }, replace: true })
  }

  return (
    <div className={css.stack}>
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
      <QueryView query={list} empty={null} shape="table">
        {(data) => (
          <Table<Application>
            label="分销申请"
            boxed
            fixedLayout
            onRowClick={setViewing}
            rows={data.items}
            rowKey={(a) => a.id}
            empty={<div className={css.empty}>{filter === 'pending' ? '没有待审核的申请' : '没有申请'}</div>}
            columns={[
              {
                key: 'user',
                header: '申请人',
                // 12-06：两列都是「主文字一行 + 灰字一行」，行高一致、首行对齐；不写「联系方式：」「预计：」前缀
                render: (a) => (
                  <span className={css.cell}>
                    <a className={css.main} href={href(`/users/list/${a.user_id}`)} title={a.email} onClick={(e) => e.stopPropagation()}>
                      {a.email || '已注销的用户'}
                    </a>
                    <span className={css.sub}>{a.contact}</span>
                    <span className={`${css.sub} m-only`}>{formatDateTime(a.created_at)}</span>
                  </span>
                ),
              },
              {
                key: 'channel',
                header: '销售渠道 · 预计销量',
                width: '38%',
                hideOnMobile: true,
                render: (a) => {
                  const sub = [a.expected_volume, a.status === 'rejected' && a.reject_reason ? `驳回：${a.reject_reason}` : ''].filter(Boolean).join(' · ')
                  return (
                    <span className={css.cell}>
                      {a.channel ? <Truncate text={a.channel} /> : <EmptyValue />}
                      {sub && <Truncate text={sub} className={css.sub} />}
                    </span>
                  )
                },
              },
              { key: 'at', header: '提交时间', width: '150px', hideOnMobile: true, render: (a) => formatDateTime(a.created_at) },
              {
                // 状态与按钮共用一列：按状态筛过时每行都一样，只在「全部」里写
                key: 'actions',
                header: filter === '' ? '状态' : '',
                width: '150px',
                align: 'right',
                render: (a) => {
                  if (a.status !== 'pending') return filter === '' ? <Tag tone={APPLICATION_STATUS[a.status].tone}>{APPLICATION_STATUS[a.status].label}</Tag> : null
                  return (
                    <span className={css.acts} onClick={(e) => e.stopPropagation()}>
                      <Button size="sm" variant="primary" onClick={() => setApproving(a)}>
                        通过
                      </Button>
                      <Button size="sm" onClick={() => setRejecting(a)}>
                        驳回
                      </Button>
                    </span>
                  )
                },
              },
            ]}
            footer={data.total > PAGE ? <Pager inline total={data.total} limit={PAGE} offset={offset} onChange={setOffset} /> : undefined}
          />
        )}
      </QueryView>
      <ApplicationDetail
        application={viewing}
        onClose={() => setViewing(null)}
        onApprove={(a) => {
          setViewing(null)
          setApproving(a)
        }}
        onReject={(a) => {
          setViewing(null)
          setRejecting(a)
        }}
      />
      <ApproveDialog key={approving?.id ?? ''} application={approving} onClose={() => setApproving(null)} />
      <RejectDialog application={rejecting} onClose={() => setRejecting(null)} />
    </div>
  )
}

/** 点整行看申请全文（列表里销售渠道只留一行）；待审核的看完直接在这里通过或驳回 */
function ApplicationDetail({
  application: a,
  onClose,
  onApprove,
  onReject,
}: {
  application: Application | null
  onClose: () => void
  onApprove: (a: Application) => void
  onReject: (a: Application) => void
}) {
  return (
    <Modal
      open={a !== null}
      onClose={onClose}
      title="分销申请"
      subtitle={a?.email}
      actions={
        a?.status === 'pending' ? (
          <>
            <Button size="dialog" onClick={() => onReject(a)}>
              驳回
            </Button>
            <Button size="dialog" variant="primary" onClick={() => onApprove(a)}>
              通过
            </Button>
          </>
        ) : (
          <Button size="dialog" onClick={onClose}>
            关闭
          </Button>
        )
      }
    >
      {a && (
        <KvList labelWidth={88}>
          <KvRow label="联系方式">{a.contact}</KvRow>
          <KvRow label="销售渠道">
            <span className={css.lines}>{a.channel || '没填'}</span>
          </KvRow>
          <KvRow label="预计销量">{a.expected_volume || '没填'}</KvRow>
          <KvRow label="提交时间">
            <Time at={a.created_at} variant="absolute" />
          </KvRow>
          {a.reviewed_at && (
            <KvRow label="审核时间">
              <Time at={a.reviewed_at} variant="absolute" />
            </KvRow>
          )}
          {a.reject_reason && <KvRow label="驳回原因">{a.reject_reason}</KvRow>}
        </KvList>
      )}
    </Modal>
  )
}

// 通过时可以一并定专属折扣与每天上限（留空跟统一值）；专属折扣比统一折扣更优惠时要再确认一次（用户 12-01 定），
// 后端没收到确认回 409、带当时的统一折扣，同样进确认
function ApproveDialog({ application, onClose }: { application: Application | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const unified = useResellerSettings().data
  const [discount, setDiscount] = useState('')
  const [dailyLimit, setDailyLimit] = useState('')
  const [errors, setErrors] = useState<Record<string, string | undefined>>({})
  // 要确认时是当时的统一折扣（万分比），否则 null
  const [confirming, setConfirming] = useState<number | null>(null)
  const close = () => {
    setDiscount('')
    setDailyLimit('')
    setErrors({})
    setConfirming(null)
    onClose()
  }
  const approve = useMutation({
    mutationFn: (body: ApproveBody & { confirm_above_unified?: true }) => api.post(`v1/reseller/applications/${application!.id}/approve`, z.undefined(), { body }),
    onSuccess: () => {
      toast(`已通过 ${application!.email}，对方刷新分销中心就能开订阅`)
      void invalidate()
      close()
    },
    onError: (e) => {
      const u = unifiedFromConflict(e)
      if (u !== undefined) return setConfirming(u)
      if (!fail(e, (f) => setErrors({ discount_bp: f.discount_bp, daily_limit: f.daily_limit }))) close()
      void invalidate()
    },
  })
  const built = approveBody(discount, dailyLimit)
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if ('errors' in built) return setErrors(built.errors)
    if (aboveUnified(built.body.discount_bp, unified?.discount_bp)) return setConfirming(unified!.discount_bp)
    approve.mutate(built.body)
  }
  const confirm = () => ('body' in built ? approve.mutateAsync({ ...built.body, confirm_above_unified: true }).then(() => undefined) : undefined)
  const unifiedDiscount = unified ? `统一折扣（${discountText(unified.discount_bp)}）` : '统一折扣'
  const unifiedLimit = unified ? `统一上限（每天 ${unified.daily_limit} 份）` : '统一上限'
  const ownBp = 'body' in built ? built.body.discount_bp : null
  return (
    <Modal
      open={application !== null}
      onClose={close}
      dismissible={!approve.isPending}
      title={confirming !== null ? '比统一折扣更优惠，确认通过？' : '通过这条分销申请？'}
      subtitle={application?.email}
      actions={
        confirming !== null ? (
          <>
            <Button size="dialog" onClick={() => setConfirming(null)} disabled={approve.isPending}>
              返回修改
            </Button>
            {/* 和「通过」在同一个位置：双击的第二下不算确认 */}
            {/* 通过分销申请不算高风险（可以再停用），普通确认（xiaobai 12-06 定的长按清单） */}
            <Button size="dialog" variant="primary" busy={approve.isPending} onClick={(e) => e.detail < 2 && void confirm()}>
              确认通过
            </Button>
          </>
        ) : (
          <>
            <Button size="dialog" onClick={close} disabled={approve.isPending}>
              取消
            </Button>
            <Button size="dialog" variant="primary" type="submit" form="reseller-approve" busy={approve.isPending}>
              通过
            </Button>
          </>
        )
      }
    >
      {application && (
        <form id="reseller-approve" className={css.stack} onSubmit={submit} noValidate>
          <Input
            label="专属折扣（选填）"
            suffix="%"
            inputMode="decimal"
            value={discount}
            onChange={(e) => {
              setDiscount(e.target.value)
              setErrors((x) => ({ ...x, discount_bp: undefined }))
              setConfirming(null)
            }}
            placeholder={`留空跟${unifiedDiscount}`}
            error={errors.discount_bp && <span className={css.note2}>{errors.discount_bp}</span>}
            data-autofocus=""
            hint={
              confirming !== null && ownBp !== null ? (
                <span className={`${css.note2} ${css.warnText}`} role="alert">
                  {aboveUnifiedText(ownBp, confirming)}。开通与续费照专属折扣算。
                </span>
              ) : (
                <span className={css.note2}>0 表示按零售价</span>
              )
            }
          />
          <Input
            label="每天最多新开（选填）"
            suffix="份"
            inputMode="numeric"
            value={dailyLimit}
            onChange={(e) => {
              setDailyLimit(e.target.value)
              setErrors((x) => ({ ...x, daily_limit: undefined }))
            }}
            placeholder={`留空跟${unifiedLimit}`}
            error={errors.daily_limit}
          />
        </form>
      )}
    </Modal>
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
            hint="对方看得到"
          />
        </form>
      )}
    </Modal>
  )
}
