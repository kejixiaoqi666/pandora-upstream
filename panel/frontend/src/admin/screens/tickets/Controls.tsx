import { useMutation } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { useApi } from '../../../shell/runtime'
import { ConfirmModal, Select, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { okSchema, useInvalidateTickets, type StatusAction, type TicketDetail, type TicketStatus } from './queries'
import { STATUS_OPTIONS } from './logic'

export interface TicketControls {
  /** 状态下拉：<Select size="sm" aria-label="状态" options={STATUS_OPTIONS(t.status)} value={t.status} …/> */
  status: ReactNode
  /** 升级：已升级（标题旁有标签）或已解决的不给按钮；open() 打开确认框 */
  escalate: { available: boolean; open: () => void }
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
    mutationFn: (body: { status: StatusAction }) =>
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
    // 标为已解决用户看得到，先问一句；不填说明，请求体不带 reason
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
      <ConfirmModal
        open={closing}
        title="标为已解决"
        body="用户会看到工单已解决。之后任何一方回复都会重新打开它。"
        confirmLabel="标为已解决"
        tone="primary"
        onCancel={() => setClosing(false)}
        onConfirm={() =>
          setStatus.mutateAsync({ status: 'resolved' }).then(
            () => setClosing(false),
            (e: unknown) => {
              fail(e, { intent: statusKey })
            },
          )
        }
      />
    </>
  )

  return {
    status: statusNode,
    escalate: {
      available: t.escalated_at === undefined && t.status === 'open',
      open: () => setEscalating(true),
    },
    dialogs,
  }
}
