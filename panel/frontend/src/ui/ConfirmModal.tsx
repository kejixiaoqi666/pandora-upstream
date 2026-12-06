import { createContext, useContext, useState, type ReactNode } from 'react'
import { Button } from './Button'
import { HoldButton } from './HoldButton'
import { Modal } from './Modal'

// 单独一个文件：登录页的验证码、拦截框只用 Modal，长按确认（HoldButton 与令牌表）不进登录首屏包（web/app_test.go 首屏预算）。
// 后台的高风险操作（不可撤销、影响他人或大范围、删数据、踢人下线、动钱）一律长按确认（12-06 定）：
// 后台外框包一层 HoldDangerConfirms，危险确认框的确认键就换成长按，页面不用逐个改。
// 用户端不包，危险确认照旧点一下。
const HoldDangerContext = createContext(false)
export const HoldDangerConfirms = HoldDangerContext.Provider

export interface ConfirmModalProps {
  open: boolean
  title: ReactNode
  /** 规范：先说后果，不写「确定要执行此操作吗？」 */
  body: ReactNode
  /** 规范：动词开头写清楚结果，不写「确定」 */
  confirmLabel: string
  cancelLabel?: string
  tone?: 'primary' | 'danger'
  /** 返回 Promise 时按钮显示进行中，期间不能关闭 */
  onConfirm: () => void | Promise<void>
  onCancel: () => void
}

export function ConfirmModal({ open, title, body, confirmLabel, cancelLabel = '取消', tone = 'primary', onConfirm, onCancel }: ConfirmModalProps) {
  const [busy, setBusy] = useState(false)
  const hold = useContext(HoldDangerContext) && tone === 'danger'
  const confirm = async () => {
    setBusy(true)
    try {
      await onConfirm()
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal
      open={open}
      onClose={onCancel}
      title={title}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </Button>
          {hold ? (
            <HoldButton size="dialog" variant="danger" onConfirm={confirm} confirmAgainLabel={`再点一次确认${holdVerb(confirmLabel)}`}>
              {`按住${holdVerb(confirmLabel)}`}
            </HoldButton>
          ) : (
            <Button size="dialog" variant={tone} busy={busy} onClick={confirm}>
              {confirmLabel}
            </Button>
          )}
        </>
      }
    >
      {body}
    </Modal>
  )
}

/** 「确认停用」→「停用」：长按键写成「按住停用」，不写「按住确认停用」 */
function holdVerb(label: string): string {
  return label.replace(/^确认/, '')
}
