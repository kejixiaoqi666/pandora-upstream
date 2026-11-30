import { useId, useState, type ReactNode } from 'react'
import { Button } from './Button'
import css from './DangerConfirm.module.css'
import { HoldButton } from './HoldButton'
import { TextArea } from './Input'
import { Modal } from './Modal'

// ---------------------------------------------------------------------------
// 危险确认弹窗：不可撤销操作的统一确认（规划第 9 节「长按确认」）。内容固定四块：
//   1. 对象名和会发生什么（title + consequence）
//   2. 会保留什么（keeps，可选）
//   3. 预检接口给的风险（risks；undefined = 预检中，空数组 = 没有风险、这一块不显示）
//   4. 可选的原因框（reason；原因选填，空也能确认）
// 底部左边「取消」（打开时焦点在它上面），右边长按确认按钮，文字写结果，如「按住删除」。
// 按满后按钮转圈、弹窗不能关；onConfirm 成功由调用方关弹窗并提示，失败把错误留在弹窗里、按钮复原。
// ---------------------------------------------------------------------------
export interface DangerRisk {
  /** 一句话的风险，如「还有 12 人在线」 */
  title: ReactNode
  /** 补充说明，如「删除后他们会在下次刷新订阅时失去这条线路」 */
  detail?: ReactNode
}

export interface DangerConfirmProps {
  open: boolean
  onClose: () => void
  /** 标题：动作 + 对象名，如「删除节点「东京 01」」 */
  title: ReactNode
  /** 会发生什么 */
  consequence: ReactNode
  /** 会保留什么（历史流量、账本、审计照留） */
  keeps?: ReactNode
  /** 预检得到的风险：undefined 表示还在预检，[] 表示没有风险 */
  risks?: readonly DangerRisk[]
  /** 给了就显示选填的原因框，确认时把内容交给 onConfirm */
  reason?: { label?: string; placeholder?: string }
  /** 长按按钮的文字，写结果：「按住删除」 */
  confirmLabel: string
  /** 读屏两次确认时第一次点击后的文字：「再点一次确认删除」 */
  confirmAgainLabel?: string
  onConfirm: (reason: string) => Promise<void>
  /** 关闭前的提示：「只是暂时不用？改为隐藏」一类的替代动作，放在后果下面 */
  alternative?: ReactNode
}

interface ShownError {
  message: string
  requestId?: string
}

function describeError(err: unknown): ShownError {
  if (err instanceof Error && err.message) {
    const requestId = (err as { requestId?: unknown }).requestId
    return { message: err.message, requestId: typeof requestId === 'string' ? requestId : undefined }
  }
  return { message: '操作没有完成，请稍后再试。' }
}

export function DangerConfirm({
  open,
  onClose,
  title,
  consequence,
  keeps,
  risks,
  reason,
  confirmLabel,
  confirmAgainLabel,
  onConfirm,
  alternative,
}: DangerConfirmProps) {
  const [running, setRunning] = useState(false)
  const [error, setError] = useState<ShownError | null>(null)
  const [reasonText, setReasonText] = useState('')
  const riskId = useId()

  // 每次打开都从干净的状态开始（渲染时对比上一次的 open，不在 effect 里 setState）
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setRunning(false)
      setError(null)
      setReasonText('')
    }
  }

  const checking = risks === undefined

  const confirm = async () => {
    setRunning(true)
    setError(null)
    try {
      await onConfirm(reasonText.trim())
    } catch (err) {
      setError(describeError(err))
      // 让长按按钮退回初始状态，可以再按一次
      throw err
    } finally {
      setRunning(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={title}
      size={440}
      dismissible={!running}
      footerStart={
        <Button size="dialog" onClick={onClose} disabled={running} data-autofocus="">
          取消
        </Button>
      }
      actions={
        <HoldButton onConfirm={confirm} disabled={checking} confirmAgainLabel={confirmAgainLabel}>
          {confirmLabel}
        </HoldButton>
      }
    >
      <div className={css.section}>
        <div className={css.what}>{consequence}</div>
        {alternative}
      </div>
      {keeps != null && (
        <div className={css.section}>
          <div className={css.label}>会保留</div>
          <div>{keeps}</div>
        </div>
      )}
      {checking ? (
        <div className={css.checking} role="status">
          正在检查影响…
        </div>
      ) : (
        risks.length > 0 && (
          <div className={css.section}>
            <span id={riskId} className={css.label}>
              {risks.length === 1 ? '请注意' : `请注意这 ${risks.length} 点`}
            </span>
            <ul className={css.risks} aria-labelledby={riskId}>
              {risks.map((r, i) => (
                <li key={i} className={css.risk}>
                  <span className={css.riskTitle}>{r.title}</span>
                  {r.detail != null && <span className={css.riskDetail}>{r.detail}</span>}
                </li>
              ))}
            </ul>
          </div>
        )
      )}
      {reason && (
        <TextArea
          label={reason.label ?? '原因（选填）'}
          placeholder={reason.placeholder ?? '写给以后查审计的人看'}
          value={reasonText}
          onChange={(e) => setReasonText(e.target.value)}
          disabled={running}
          rows={2}
        />
      )}
      {error && (
        <div className={css.error} role="alert">
          {error.message}
          {error.requestId && <span className={css.requestId}>请求号 {error.requestId}</span>}
        </div>
      )}
    </Modal>
  )
}
