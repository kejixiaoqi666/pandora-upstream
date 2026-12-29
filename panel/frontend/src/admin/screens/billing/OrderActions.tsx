import { useEffect, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, HoldButton, Input, Modal, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { useInvalidateUsers } from '../users/queries'
import { cancelledSchema, markedPaidSchema, useInvalidateBilling, useOrder, type OrderDetail } from './queries'
import css from './Orders.module.css'
import { canCancel, canMarkPaid, markPaidEffect, markPaidToast, reasonProblem, referenceProblem } from './logic'

export type OrderRowAction = 'cancel' | 'mark_paid'

/**
 * 列表行末的「标记已支付 / 取消」（2026-11-10 后台 UI 第 3 批）：行上没有 state_version 与应付明细，
 * 先取详情再弹与详情页同一个确认框；取回来发现已不能做（别人刚改过）就提示并收起。
 */
export function OrderRowDialogs({ id, action, onClose }: { id: string; action: OrderRowAction; onClose: () => void }) {
  const q = useOrder(id)
  const toast = useToast()
  const o = q.data
  const allowed = o ? (action === 'cancel' ? canCancel(o) : canMarkPaid(o)) : null
  useEffect(() => {
    if (allowed !== false) return
    toast('订单状态已变化，请刷新后再操作', 'danger')
    onClose()
  }, [allowed, toast, onClose])
  if (!o || !allowed) return null
  return action === 'cancel' ? <CancelDialog o={o} open onClose={onClose} /> : <MarkPaidDialog o={o} open onClose={onClose} />
}

/** 取消订单：不填原因，请求体不带 reason，用户那边显示「已由管理员取消」 */
export function CancelDialog({ o, open, onClose }: { o: OrderDetail; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const [busy, setBusy] = useState(false)

  const submit = async () => {
    const body = { expected_state_version: o.state_version }
    setBusy(true)
    try {
      const r = await api.post(`v1/orders/${encodeURIComponent(o.id)}/cancel`, cancelledSchema, {
        body,
        idempotencyKey: intent.keyFor([o.id, body]),
      })
      intent.reset()
      toast(r.already_terminal ? '订单早已取消' : `订单 ${o.order_no} 已取消`)
      onClose()
    } catch (e) {
      fail(e, { intent })
      if (isApiError(e, 'conflict')) onClose()
      // 抛出让长按键复原，可以再按一次（HoldButton：resolve 才算完成）
      throw e
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      dismissible={!busy}
      title="取消订单？"
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            不取消
          </Button>
          {/* 撤不回：长按确认（xiaobai 12-06 定） */}
          <HoldButton size="dialog" variant="danger" busy={busy} onConfirm={() => submit()}>
            按住取消订单
          </HoldButton>
        </>
      }
    >
      <div className={css.dialogBody}>
        <p className={css.dialogText}>
          {o.order_no} 取消后不能恢复，未完成的支付尝试会一并关闭；取消后才到账的钱会进「待处理到账」。
        </p>
      </div>
    </Modal>
  )
}

/** 标记已支付：凭证号与收款说明填在同一个框里，按住确认键才提交；没填好就标出来、不提交 */
export function MarkPaidDialog({ o, open, onClose }: { o: OrderDetail; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const invalidateUsers = useInvalidateUsers()
  const [reference, setReference] = useState('')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  // 关闭时清空，下次打开从头填（不在 effect 里 setState）
  const close = () => {
    setReference('')
    setReason('')
    setErrors({})
    onClose()
  }

  const submit = async () => {
    const local: Record<string, string> = {}
    const r = referenceProblem(reference)
    if (r) local.reference = r
    const why = reasonProblem(reason, '收款说明')
    if (why) local.reason = why
    if (Object.keys(local).length) {
      setErrors(local)
      throw new Error('没填好')
    }
    const body = { reason: reason.trim(), reference: reference.trim() }
    setBusy(true)
    try {
      await api.post(`v1/orders/${encodeURIComponent(o.id)}/mark-paid`, markedPaidSchema, {
        body,
        idempotencyKey: intent.keyFor([o.id, body]),
      })
      intent.reset()
      toast(markPaidToast(o.kind))
      close()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
      // 抛出让长按键复原，可以改了再按
      throw e
    } finally {
      setBusy(false)
      void invalidate()
      void invalidateUsers()
    }
  }

  return (
    <Modal
      open={open}
      onClose={close}
      dismissible={!busy}
      title="标记已支付"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={busy}>
            取消
          </Button>
          <HoldButton size="dialog" variant="primary" busy={busy} onConfirm={submit}>
            按住标记已支付
          </HoldButton>
        </>
      }
    >
      <div className={css.dialogBody}>
        <p className={css.dialogText}>{markPaidEffect(o)}</p>
        <Input
          mono
          label="线下凭证号"
          placeholder="银行流水号、收据编号等"
          hint="一张凭证只能用于一张订单"
          value={reference}
          onChange={(e) => {
            setReference(e.target.value)
            setErrors((f) => ({ ...f, reference: '' }))
          }}
          error={errors.reference}
          data-autofocus=""
        />
        <Input
          label="收款说明（写入审计）"
          placeholder="至少 5 个字"
          value={reason}
          onChange={(e) => {
            setReason(e.target.value)
            setErrors((f) => ({ ...f, reason: '' }))
          }}
          error={errors.reason}
        />
      </div>
    </Modal>
  )
}
