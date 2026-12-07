import { Fragment, type ReactElement, type ReactNode } from 'react'
import { Button, Modal } from '../../ui'
import css from './ActionModal.module.css'

/**
 * 对话框的通用骨架：进行中不可关、按钮用动词。
 * 高风险（撤销不回来、踢人下线、动钱，清单见 tests/high-risk-confirm.test.ts）的确认键用 holdButton 传一个 HoldButton，写「按住××」。
 * 提交方自己接错误、不往外抛，长按按满后会停在「完成」；这里按 busy 换一个新的，失败后复原成能再按。
 */
export function ActionModal({
  open,
  title,
  busy,
  confirm,
  tone = 'primary',
  holdButton,
  disabled = false,
  onCancel,
  onConfirm,
  children,
}: {
  open: boolean
  title: string
  busy: boolean
  confirm: string
  tone?: 'primary' | 'danger'
  holdButton?: ReactElement
  disabled?: boolean
  onCancel: () => void
  onConfirm: () => void
  children: ReactNode
}) {
  return (
    <Modal
      open={open}
      onClose={onCancel}
      dismissible={!busy}
      title={title}
      actions={
        <>
          <Button size="dialog" onClick={onCancel} disabled={busy}>
            取消
          </Button>
          {holdButton ? (
            <Fragment key={String(busy)}>{holdButton}</Fragment>
          ) : (
            <Button size="dialog" variant={tone} busy={busy} disabled={disabled} onClick={onConfirm}>
              {confirm}
            </Button>
          )}
        </>
      }
    >
      <div className={css.dialogBody}>{children}</div>
    </Modal>
  )
}
