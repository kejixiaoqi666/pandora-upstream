import { useMutation } from '@tanstack/react-query'
import { useMemo, useState, type FormEvent } from 'react'
import { formatMoney } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import {
  isUSDTMethod,
  looksLikeTxHash,
  payoutReferenceHint,
  withdrawMethodLabel,
} from '../../../core/withdraw-methods'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Checkbox, ConfirmModal, Empty, FilterTabs, HoldButton, Input, Modal, QueryView, StatStrip, Tag, TextArea, useToast } from '../../../ui'
import { BatchRunModal } from '../../BatchRunModal'
import { createBatchKeys, sumMinor } from '../../batch'
import { BulkAction, BulkBar, Row, RowList } from '../../kit'
import local from './Commission.module.css'
import { CommissionSettings } from './CommissionSettings'
import { commissionStats, withdrawalState } from './commission-model'
import { formatShortDateTime, type FieldErrors } from '../marketing/logic'
import css from '../marketing/marketing.module.css'
import { ReviewEntries } from './ReviewEntries'
import { useCommissionOverview, useFailure, useIntentKey, useInvalidateMarketing, useWithdrawals, type WithdrawalFilter } from '../marketing/queries'
import { paidResponse, reviewResponse, type CommissionOverview, type Withdrawal } from '../marketing/schemas'

type CommissionTab = 'review' | 'withdraw' | 'settings'

export function Commission({ rest }: { rest: string[] }) {
  const overview = useCommissionOverview()
  const rawTab = rest[0]
  const currentTab: CommissionTab =
    rawTab === 'withdraw' || rawTab === 'settings' ? rawTab : 'review'

  const onTabChange = (nextTab: CommissionTab) => {
    navigate(`/payment/commission/${nextTab}`)
  }

  const tabItems = [
    {
      value: 'review' as const,
      label: '待复核佣金',
      count: overview.data?.need_review,
    },
    {
      value: 'withdraw' as const,
      label: '提现申请',
      count: overview.data?.waiting_withdrawals,
    },
    {
      value: 'settings' as const,
      label: '规则设置',
    },
  ]

  return (
    <div className={css.stack}>
      <StatStrip label="佣金统计" items={overview.data ? commissionStats(overview.data) : undefined} />
      <FilterTabs<CommissionTab>
        label="佣金与提现"
        value={currentTab}
        items={tabItems}
        onChange={onTabChange}
      />
      {currentTab === 'review' && <ReviewEntries />}
      {currentTab === 'withdraw' && <Withdrawals />}
      {currentTab === 'settings' && (
        <QueryView query={overview} rows={4} isEmpty={() => false} empty={null}>
          {(data: CommissionOverview) => {
            const settingsKey = `${data.rate_percent}-${data.freeze_days}-${data.min_withdraw}-${data.scope}-${data.distribution_enabled}-${data.distribution_levels.join('/')}-${data.withdraw_enabled}-${data.withdraw_methods.join(',')}`
            return <CommissionSettings key={settingsKey} overview={data} />
          }}
        </QueryView>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 提现申请
// ---------------------------------------------------------------------------
type Dialog =
  | { kind: 'approve'; withdrawal: Withdrawal }
  | { kind: 'reject'; withdrawal: Withdrawal }
  | { kind: 'pay'; withdrawal: Withdrawal }
  | null

function Withdrawals() {
  const loc = useHashLocation()
  const api = useApi()
  const toast = useToast()
  const invalidate = useInvalidateMarketing()
  const rawStatus = loc.query.get('status')
  const filter: WithdrawalFilter =
    rawStatus === 'done' || rawStatus === 'all' ? rawStatus : 'open'

  const list = useWithdrawals(filter)
  const [dialog, setDialog] = useState<Dialog>(null)
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  // 批量：approve 作用于勾中的「待审核」，pay 作用于勾中的「待打款」
  const [batch, setBatch] = useState<'approve' | 'pay' | null>(null)
  const [payRef, setPayRef] = useState('')
  // 标记打款有幂等 scope：按提现 id 记一把键，本次会话里断网重试、「重试失败的」都用同一把，后端回放不重复出账
  const payKeys = useMemo(() => createBatchKeys(), [])

  const pickedRows = (list.data ?? []).filter((w) => picked.has(w.id))
  const approvePicked = pickedRows.filter((w) => withdrawalState(w.status).canReview)
  const payPicked = pickedRows.filter((w) => withdrawalState(w.status).canPay)

  const onFilterChange = (nextFilter: WithdrawalFilter) => {
    setPicked(new Set())
    navigate('/payment/commission/withdraw', {
      query: nextFilter === 'open' ? undefined : { status: nextFilter },
      replace: true,
    })
  }

  const toggle = (id: string) => {
    const next = new Set(picked)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    setPicked(next)
  }

  const emptyTitle =
    filter === 'open'
      ? '没有待处理的提现'
      : filter === 'done'
        ? '还没有处理完的提现'
        : '还没有提现申请'

  // 批量结束：失败的留在勾选里，方便「重试失败的」；成功的从选择里去掉
  const afterBatch = (result: { processed: boolean; failedIds: string[] }) => {
    if (result.processed) setPicked(new Set(result.failedIds))
    setBatch(null)
    setPayRef('')
  }

  return (
    <div>
      <div className={local.filterRow}>
        <FilterTabs<WithdrawalFilter>
          label="提现状态筛选"
          value={filter}
          onChange={onFilterChange}
          items={[
            { value: 'open', label: '处理中' },
            { value: 'done', label: '已完成' },
            { value: 'all', label: '全部' },
          ]}
        />
      </div>

      <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
        <BulkAction onClick={() => setBatch('approve')} disabled={approvePicked.length === 0}>
          批量通过{approvePicked.length > 0 ? ` ${approvePicked.length}` : ''}
        </BulkAction>
        <BulkAction onClick={() => setBatch('pay')} disabled={payPicked.length === 0}>
          批量记录打款{payPicked.length > 0 ? ` ${payPicked.length}` : ''}
        </BulkAction>
      </BulkBar>

      <QueryView query={list} empty={<Empty bare title={emptyTitle} />}>
        {(rows) => {
          const processable = rows.filter((w) => withdrawalState(w.status).canReview || withdrawalState(w.status).canPay)
          const pickedCount = processable.filter((w) => picked.has(w.id)).length
          const allPicked = processable.length > 0 && pickedCount === processable.length
          return (
            <>
              {processable.length > 0 && (
                <div className={local.selectAllRow}>
                  <Checkbox
                    small
                    label={`全选可处理的 ${processable.length} 条`}
                    checked={allPicked}
                    indeterminate={pickedCount > 0 && !allPicked}
                    onChange={() => setPicked(allPicked ? new Set() : new Set(processable.map((w) => w.id)))}
                  />
                </div>
              )}
              <Card flush>
                <RowList label="提现申请">
                  {rows.map((w) => (
                    <WithdrawalItemRow
                      key={w.id}
                      withdrawal={w}
                      onDialog={setDialog}
                      checked={picked.has(w.id)}
                      onToggle={() => toggle(w.id)}
                    />
                  ))}
                </RowList>
              </Card>
            </>
          )
        }}
      </QueryView>
      <ApproveDialog withdrawal={dialog?.kind === 'approve' ? dialog.withdrawal : null} onClose={() => setDialog(null)} />
      <RejectDialog withdrawal={dialog?.kind === 'reject' ? dialog.withdrawal : null} onClose={() => setDialog(null)} />
      <PayDialog withdrawal={dialog?.kind === 'pay' ? dialog.withdrawal : null} onClose={() => setDialog(null)} />

      {batch === 'approve' && (
        <BatchRunModal<Withdrawal>
          title="批量通过提现"
          verb="通过"
          rows={approvePicked}
          summary={`通过后进入「待打款」。本次 ${approvePicked.length} 笔，合计 ${formatMoney(sumMinor(approvePicked.map((w) => w.amount)))}。`}
          batch={{
            id: (w) => w.id,
            label: (w) => w.email,
            run: async (w) => {
              await api.post(`v1/withdrawals/${w.id}/review`, reviewResponse, { body: { action: 'approve' } })
            },
          }}
          onSettled={() => void invalidate()}
          onClose={afterBatch}
        />
      )}

      {batch === 'pay' && (
        <BatchRunModal<Withdrawal>
          title="批量记录打款"
          verb="记录打款"
          rows={payPicked}
          canConfirm={payRef.trim().length > 0}
          summary={`这批共用一个转账流水号（如一次银行批量代付的回单号）。本次 ${payPicked.length} 笔，合计 ${formatMoney(sumMinor(payPicked.map((w) => w.amount)))}，记录后从账本扣出、不能撤销。`}
          batch={{
            id: (w) => w.id,
            label: (w) => w.email,
            run: async (w) => {
              const body = { payout_reference: payRef.trim() }
              await api.post(`v1/withdrawals/${w.id}/paid`, paidResponse, { body, idempotencyKey: payKeys.keyFor(w.id) })
              payKeys.clear(w.id)
            },
          }}
          onSettled={() => {
            toast('已记录打款')
            void invalidate()
          }}
          onClose={afterBatch}
        >
          <Input label="转账流水号（这批共用）" mono value={payRef} onChange={(e) => setPayRef(e.target.value)} data-autofocus="" />
        </BatchRunModal>
      )}
    </div>
  )
}

function WithdrawalItemRow({
  withdrawal: w,
  onDialog,
  checked,
  onToggle,
}: {
  withdrawal: Withdrawal
  onDialog: (d: Dialog) => void
  checked: boolean
  onToggle: () => void
}) {
  const state = withdrawalState(w.status)
  const selectable = state.canReview || state.canPay

  const metaText = `${formatShortDateTime(w.requested_at)} · ${withdrawMethodLabel(w.method)} · ${w.payout_detail || '未填收款信息'}${
    w.status === 'rejected' && w.reject_reason ? ` · 驳回理由：${w.reject_reason === 'account_deleted' ? '账号已注销' : w.reject_reason}` : ''
  }${w.status === 'paid' && w.payout_reference ? ` · 流水号 ${w.payout_reference}` : ''}${
    w.status === 'paid' && w.paid_usdt_amount ? ` · 实付 ${w.paid_usdt_amount} USDT` : ''
  }`

  return (
    <Row
      lead={selectable ? <Checkbox small aria-label={`选择 ${w.email}`} checked={checked} onChange={onToggle} /> : undefined}
      title={w.email}
      meta={metaText}
      value={<span title={`累计获得 ${formatMoney(w.earned_total)}`}>{formatMoney(w.amount)}</span>}
      actions={
        <>
          <Tag tone={state.tone}>{state.label}</Tag>
          {state.canReview && (
            <>
              <Button size="sm" onClick={() => onDialog({ kind: 'approve', withdrawal: w })}>
                通过
              </Button>
              <Button size="sm" onClick={() => onDialog({ kind: 'reject', withdrawal: w })}>
                驳回
              </Button>
            </>
          )}
          {state.canPay && (
            <Button size="sm" variant="primary" onClick={() => onDialog({ kind: 'pay', withdrawal: w })}>
              记录打款
            </Button>
          )}
        </>
      }
    />
  )
}

function ApproveDialog({ withdrawal, onClose }: { withdrawal: Withdrawal | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()

  const onConfirm = async () => {
    if (!withdrawal) return
    try {
      await api.post(`v1/withdrawals/${withdrawal.id}/review`, reviewResponse, { body: { action: 'approve' } })
      toast('已通过，等待打款')
      void invalidate()
      onClose()
    } catch (error) {
      fail(error)
      void invalidate()
      onClose()
    }
  }

  const bodyText = withdrawal
    ? `${withdrawal.email} · ${formatMoney(withdrawal.amount)} · ${withdrawMethodLabel(withdrawal.method)}。通过后进入「待打款」，打款后再回来记录流水号。`
    : ''

  return (
    <ConfirmModal
      open={withdrawal !== null}
      title="通过这笔提现？"
      body={bodyText}
      confirmLabel="通过"
      tone="danger"
      cancelLabel="取消"
      onConfirm={onConfirm}
      onCancel={onClose}
    />
  )
}

function RejectDialog({ withdrawal, onClose }: { withdrawal: Withdrawal | null; onClose: () => void }) {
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
  const reject = useMutation({
    mutationFn: () => api.post(`v1/withdrawals/${withdrawal!.id}/review`, reviewResponse, { body: { action: 'reject', reason: reason.trim() } }),
    onSuccess: () => {
      toast('已驳回')
      void invalidate()
      close()
    },
    onError: (error) => {
      if (!fail(error, setErrors)) close()
      void invalidate()
    },
  })
  // 长按确认直接调 run：校验不过或请求失败都抛出，让按钮复原；表单回车提交走同一条路
  const run = async () => {
    if (!reason.trim()) {
      setErrors({ reason: '驳回时必须填写理由，用户会看到它' })
      throw new Error('reason required')
    }
    await reject.mutateAsync()
  }
  const submit = (event: FormEvent) => {
    event.preventDefault()
    run().catch(() => {})
  }
  return (
    <Modal
      open={withdrawal !== null}
      onClose={close}
      dismissible={!reject.isPending}
      title="驳回这笔提现？"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={reject.isPending}>
            取消
          </Button>
          {/* 撤不回：长按确认（xiaobai 12-06 定）。表单校验照旧走 submit */}
          <HoldButton size="dialog" variant="danger" busy={reject.isPending} onConfirm={run}>
            按住驳回
          </HoldButton>
        </>
      }
    >
      {withdrawal && (
        <form id="withdrawal-reject" className={css.stack} onSubmit={submit} noValidate>
          <div className={css.muted}>佣金退回用户的可提现余额。</div>
          <TextArea
            label="驳回理由"
            rows={3}
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            error={errors.reason}
            data-autofocus=""
            placeholder="如：邀请关系异常"
            hint="用户会看到这条理由"
          />
        </form>
      )}
    </Modal>
  )
}

function PayDialog({ withdrawal, onClose }: { withdrawal: Withdrawal | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const intent = useIntentKey()
  const [reference, setReference] = useState('')
  const [usdt, setUsdt] = useState('')
  const [errors, setErrors] = useState<FieldErrors>({})
  const close = () => {
    setReference('')
    setUsdt('')
    setErrors({})
    onClose()
  }
  const pay = useMutation({
    mutationFn: (body: { payout_reference: string; paid_usdt_amount?: string }) =>
      api.post(`v1/withdrawals/${withdrawal!.id}/paid`, paidResponse, {
        body,
        idempotencyKey: intent.keyFor([withdrawal!.id, body]),
      }),
    onSuccess: () => {
      intent.reset()
      toast('已记录打款')
      void invalidate()
      close()
    },
    onError: (error) => {
      if (!fail(error, { fields: setErrors, intent })) close()
      void invalidate()
    },
  })
  const method = withdrawal?.method ?? ''
  // 同驳回：长按确认调 run，失败抛出让按钮复原
  const run = async () => {
    if (!reference.trim()) {
      setErrors({ payout_reference: '请填写转账流水号，日后对账要用' })
      throw new Error('reference required')
    }
    if (isUSDTMethod(method) && !looksLikeTxHash(method, reference)) {
      setErrors({ payout_reference: '交易哈希格式不对：' + payoutReferenceHint(method) })
      throw new Error('bad tx hash')
    }
    const body: { payout_reference: string; paid_usdt_amount?: string } = {
      payout_reference: reference.trim(),
    }
    const usdtTrim = usdt.trim()
    if (usdtTrim) body.paid_usdt_amount = usdtTrim
    await pay.mutateAsync(body)
  }
  const submit = (event: FormEvent) => {
    event.preventDefault()
    run().catch(() => {})
  }
  return (
    <Modal
      open={withdrawal !== null}
      onClose={close}
      dismissible={!pay.isPending}
      title="记录打款"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={pay.isPending}>
            取消
          </Button>
          {/* 动钱、撤不回：长按确认（xiaobai 12-06 定）。表单校验照旧走 submit */}
          <HoldButton size="dialog" variant="primary" busy={pay.isPending} onConfirm={run}>
            按住记录打款
          </HoldButton>
        </>
      }
    >
      {withdrawal && (
        <form id="withdrawal-pay" className={css.stack} onSubmit={submit} noValidate>
          <div className={css.muted}>
            收款（{withdrawMethodLabel(method)}）：{withdrawal.payout_detail || '未填收款信息'}。记录后这笔佣金从账本扣出，不能撤销。
            {isUSDTMethod(method) ? ' 面板不发起链上转账，请先在钱包里转账再记录。' : ''}
          </div>
          <Input
            label={payoutReferenceHint(withdrawal.method)}
            mono
            value={reference}
            onChange={(e) => setReference(e.target.value)}
            error={errors.payout_reference}
            data-autofocus=""
          />
          {isUSDTMethod(method) && (
            <Input
              label="实付 USDT 数量（可选，仅记录）"
              inputMode="decimal"
              value={usdt}
              onChange={(e) => setUsdt(e.target.value)}
              error={errors.paid_usdt_amount}
            />
          )}
        </form>
      )}
    </Modal>
  )
}

