import { useMutation } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Modal, Select, TextArea, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { okSchema, useInvalidateTickets, type StatusAction, type TicketDetail, type TicketStatus } from './api'
import css from './Detail.module.css'
import { STATUS_OPTIONS } from './model'

export interface TicketControls {
  /** 状态下拉：<Select size="sm" aria-label="状态" options={STATUS_OPTIONS(t.status)} value={t.status} …/> */
  status: ReactNode
  /** 升级：已升级（t.escalated_at !== undefined）时按钮禁用；open() 打开确认框 */
  escalate: { escalated: boolean; open: () => void }
  /** 升级确认框 + 关闭工单对话框，调用方原样渲染一次 */
  dialogs: ReactNode
}

export function useTicketControls(t: TicketDetail): TicketControls {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateTickets()
  const statusKey = useIntentKey()
  const [closing, setClosing] = useState(false)
  const [escalating, setEscalating] = useState(false)

  const setStatus = useMutation({
    mutationFn: (body: { status: StatusAction; reason?: string }) =>
      api.post(`v1/tickets/${encodeURIComponent(t.id)}/status`, okSchema, { body, idempotencyKey: statusKey.keyFor([t.id, body]) }),
    onSuccess: (_, body) => {
      statusKey.reset()
      void invalidate()
      toast(body.status === 'escalated' ? '已升级到 L2，优先级至少为高' : body.status === 'resolved' ? '工单已标为已解决' : '工单已重新打开')
    },
  })

  const onStatus = (value: string) => {
    const status = value as TicketStatus
    if (status === t.status) return
    // 标为已解决会让用户看到说明，先问一句（选填，写进系统消息）
    if (status === 'resolved') return setClosing(true)
    setStatus.mutate({ status }, { onError: (e) => fail(e, { intent: statusKey }) })
  }

  const statusNode = (
    <Select
      size="sm"
      aria-label="状态"
      options={STATUS_OPTIONS()}
      value={t.status}
      disabled={setStatus.isPending}
      onChange={(e) => onStatus(e.target.value)}
    />
  )

  const dialogs = (
    <>
      <ConfirmModal
        open={escalating}
        title="升级到 L2？"
        // D-B-6 已决（5.A.2）方案 A：只记升级与优先级，不发通知，文案不承诺「通知二线值班」
        body="工单会标上「已升级」，优先级至少提到「高」，并在对话里留一条系统记录。目前不会自动通知任何人。"
        confirmLabel="升级"
        tone="primary"
        onCancel={() => setEscalating(false)}
        onConfirm={() =>
          setStatus.mutateAsync({ status: 'escalated' }).then(
            () => setEscalating(false),
            (e: unknown) => {
              fail(e, { intent: statusKey })
            },
          )
        }
      />
      <CloseDialog
        open={closing}
        busy={setStatus.isPending}
        onCancel={() => setClosing(false)}
        onConfirm={(reason, setError) =>
          setStatus.mutate(reason ? { status: 'resolved', reason } : { status: 'resolved' }, {
            onSuccess: () => setClosing(false),
            onError: (e) => void fail(e, { fields: (f) => setError(f.reason ?? f.status ?? '操作失败'), intent: statusKey }),
          })
        }
      />
    </>
  )

  return {
    status: statusNode,
    escalate: {
      escalated: t.escalated_at !== undefined,
      open: () => setEscalating(true),
    },
    dialogs,
  }
}

const REASON_MAX = 500

function CloseDialog({
  open,
  busy,
  onCancel,
  onConfirm,
}: {
  open: boolean
  busy: boolean
  onCancel: () => void
  onConfirm: (reason: string, setError: (message: string) => void) => void
}) {
  const [reason, setReason] = useState('')
  const [error, setError] = useState<string | null>(null)
  const tooLong = [...reason.trim()].length > REASON_MAX
  const close = () => {
    setReason('')
    setError(null)
    onCancel()
  }
  return (
    <Modal
      open={open}
      onClose={close}
      dismissible={!busy}
      title="标为已解决"
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} disabled={tooLong} onClick={() => onConfirm(reason.trim(), setError)}>
            标为已解决
          </Button>
        </>
      }
    >
      <p className={css.dialogText}>用户会看到工单已解决。之后任何一方回复都会重新打开它。</p>
      <TextArea
        label="说明（选填）"
        rows={3}
        value={reason}
        onChange={(e) => {
          setReason(e.target.value)
          setError(null)
        }}
        error={error ?? (tooLong ? `最多 ${REASON_MAX} 字` : undefined)}
        hint="会写进对话里的系统记录，用户可见。"
      />
    </Modal>
  )
}
