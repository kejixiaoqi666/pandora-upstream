// 提现的驳回与记录打款两个弹窗。
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { moneyInput } from '../../../core/format'
import { isUSDTMethod, looksLikeTxHash, payoutReferenceHint } from '../../../core/withdraw-methods'
import { useApi } from '../../../shell/runtime'
import { Button, HoldButton, Input, Modal, Money, TextArea, useToast } from '../../../ui'
import { CopyButton } from '../../kit'
import { type FieldErrors } from '../marketing/logic'
import css from '../marketing/marketing.module.css'
import { useFailure, useIntentKey, useInvalidateMarketing } from '../marketing/queries'
import { paidResponse, reviewResponse, type Withdrawal } from '../marketing/schemas'
import local from './Commission.module.css'
import { payoutParts } from './commission-model'

export function RejectDialog({ withdrawal, onClose }: { withdrawal: Withdrawal | null; onClose: () => void }) {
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
  // 长按确认调 run：校验不过或请求失败都抛出，让按钮复原。表单不接回车提交，回车一下就绕过长按了
  const run = async () => {
    if (!reason.trim()) {
      setErrors({ reason: '驳回时必须填写理由，用户会看到它' })
      throw new Error('reason required')
    }
    await reject.mutateAsync()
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
          {/* 撤不回：长按确认（xiaobai 12-06 定） */}
          <HoldButton size="dialog" variant="danger" busy={reject.isPending} onConfirm={run}>
            按住驳回
          </HoldButton>
        </>
      }
    >
      {withdrawal && (
        <form id="withdrawal-reject" className={css.stack} onSubmit={(e) => e.preventDefault()} noValidate>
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

export function PayDialog({ withdrawal, onClose }: { withdrawal: Withdrawal | null; onClose: () => void }) {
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
  const payout = withdrawal && payoutParts(withdrawal)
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
          {/* 动钱、撤不回：长按确认（xiaobai 12-06 定） */}
          <HoldButton size="dialog" variant="primary" busy={pay.isPending} onConfirm={run}>
            按住记录打款
          </HoldButton>
        </>
      }
    >
      {withdrawal && (
        <form id="withdrawal-pay" className={css.stack} onSubmit={(e) => e.preventDefault()} noValidate>
          <div className={local.pay}>
            <div>
              <span className={local.method}>付给 {withdrawal.email}</span>
              <span className={local.payAmount}>
                <Money minor={withdrawal.amount} />
                <CopyButton value={moneyInput(withdrawal.amount)} label="复制金额" />
              </span>
            </div>
            <div>
              <span className={local.method}>{payout!.method}</span>
              <span className={local.accountLine}>
                <span className={local.accountText}>{payout!.account || '未填收款信息'}</span>
                {payout!.account && <CopyButton value={payout!.account} label="复制收款账号" />}
              </span>
            </div>
          </div>
          <div className={css.muted}>面板不会代你转账：先转好，再填流水号。记录后从账本扣出，不能撤销。</div>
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
