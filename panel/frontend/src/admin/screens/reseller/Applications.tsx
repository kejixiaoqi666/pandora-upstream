import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, FilterTabs, Input, Modal, Pager, QueryView, Table, Tag, TextArea, useToast } from '../../../ui'
import { PageCount } from '../../kit'
import { formatShortDateTime } from '../marketing/logic'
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
            fixedLayout
            rows={data.items}
            rowKey={(a) => a.id}
            empty={<div className={css.empty}>{filter === 'pending' ? '没有待审核的申请' : '没有申请'}</div>}
            columns={[
              {
                key: 'user',
                header: '申请人',
                width: '300px',
                // 12-06：两列都是「主文字一行 + 灰字一行」，行高一致、首行对齐；不写「联系方式：」「预计：」前缀
                render: (a) => (
                  <span className={css.cell}>
                    <a className={css.main} href={href(`/users/list/${a.user_id}`)} title={a.email}>
                      {a.email || '已注销的用户'}
                    </a>
                    <span className={css.sub}>{a.contact}</span>
                    <span className={`${css.sub} m-only`}>{formatShortDateTime(a.created_at)}</span>
                    {/* 手机上销售渠道列收起，接在这里（改前 375 宽这一列只剩 7 px，「预计」被挤成 11 行） */}
                    {a.channel && <span className={`${css.sub} m-only`}>{a.channel}</span>}
                    {a.expected_volume && <span className={`${css.sub} m-only`}>{a.expected_volume}</span>}
                    {/* 手机上状态列收起：待审核的行有「通过 / 驳回」按钮，不必再写；已处理的写在这里 */}
                    {a.status !== 'pending' && <span className={`${css.sub} m-only`}>{APPLICATION_STATUS[a.status].label}</span>}
                  </span>
                ),
              },
              {
                key: 'channel',
                header: '销售渠道 · 预计销量',
                hideOnMobile: true,
                render: (a) => {
                  const sub = [a.expected_volume, a.status === 'rejected' && a.reject_reason ? `驳回：${a.reject_reason}` : ''].filter(Boolean).join(' · ')
                  return (
                    <span className={css.cell}>
                      {a.channel ? (
                        <span className={css.clip} title={a.channel}>
                          {a.channel}
                        </span>
                      ) : (
                        <span className={css.muted}>—</span>
                      )}
                      {sub && (
                        <span className={`${css.sub} ${css.clip}`} title={sub}>
                          {sub}
                        </span>
                      )}
                    </span>
                  )
                },
              },
              { key: 'at', header: '提交时间', width: '120px', hideOnMobile: true, render: (a) => formatShortDateTime(a.created_at) },
              {
                key: 'status',
                header: '状态',
                width: '84px',
                hideOnMobile: true,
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
            footer={data.total > PAGE ? <Pager inline total={data.total} limit={PAGE} offset={offset} onChange={setOffset} /> : undefined}
          />
        )}
      </QueryView>
      <ApproveDialog key={approving?.id ?? ''} application={approving} onClose={() => setApproving(null)} />
      <RejectDialog application={rejecting} onClose={() => setRejecting(null)} />
    </div>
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
      title="通过这条分销申请？"
      subtitle={application?.email}
      actions={
        confirming !== null ? (
          <>
            <Button size="dialog" onClick={() => setConfirming(null)} disabled={approve.isPending}>
              返回修改
            </Button>
            {/* 通过分销申请不算高风险（可以再停用），普通确认（xiaobai 12-06 定的长按清单） */}
            <Button size="dialog" variant="primary" busy={approve.isPending} onClick={() => void confirm()}>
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
            error={errors.discount_bp}
            data-autofocus=""
            hint="0 表示按零售价"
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
          {confirming !== null && ownBp !== null && (
            <p className={css.confirm} role="alert">
              {aboveUnifiedText(ownBp, confirming)}。开通与续费照专属折扣算，点下面的按钮确认通过。
            </p>
          )}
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
