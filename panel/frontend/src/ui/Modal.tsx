import { createContext, useContext, useId, useState, type ReactNode } from 'react'
import { Button } from './Button'
import { HoldButton } from './HoldButton'
import { cx } from './cx'
import css from './Modal.module.css'
import { useModalDialog } from './useModalDialog'
import { focusFirstError } from './focusError'

/** 弹窗宽度档位（设计稿）：sm=400、md=560、lg=720 是旧名字，等价于对应数字 */
export type ModalWidth = 400 | 440 | 480 | 520 | 560 | 640 | 680 | 720 | 760

export interface ModalProps {
  open: boolean
  onClose: () => void
  title: ReactNode
  /** 标题上方的小字，如「敏感操作」 */
  eyebrow?: ReactNode
  /** 标题下的一行灰字说明 */
  subtitle?: ReactNode
  /** 标题行右侧（如状态标签、关闭按钮） */
  headExtra?: ReactNode
  /** 底部右侧操作：次操作在前、主操作在后（size="dialog" 的 Button） */
  actions?: ReactNode
  /** 底部左侧（如危险的文字按钮「作废」「删除」） */
  footerStart?: ReactNode
  /** 宽度：数字档位或旧名字，默认 400；确认类弹窗不超过 480，表单类用 md / lg */
  size?: 'sm' | 'md' | 'lg' | ModalWidth
  /** 详情类：高度固定为 min(860px, 100vh - 32px)，头、底固定，内容区滚动 */
  tall?: boolean
  /** 头部与内容、内容与底部之间画分隔线（内容会滚动的弹窗用） */
  divided?: boolean
  /** false 时 Esc 与点遮罩都不关闭，用于进行中的提交 */
  dismissible?: boolean
  className?: string
  /** 内容区的 className（如去掉内边距，放整块页签） */
  bodyClassName?: string
  children?: ReactNode
}

function resolveWidth(size: ModalProps['size']): number {
  if (typeof size === 'number') return size
  if (size === 'md') return 560
  if (size === 'lg') return 720
  return 400
}

export function Modal({
  open,
  onClose,
  title,
  eyebrow,
  subtitle,
  headExtra,
  actions,
  footerStart,
  size = 400,
  tall = false,
  divided = false,
  dismissible = true,
  className,
  bodyClassName,
  children,
}: ModalProps) {
  const { ref, onCancel, onClick } = useModalDialog(open, onClose, dismissible)
  const titleId = useId()
  const px = `${resolveWidth(size)}px`

  return (
    <dialog ref={ref} className={css.overlay} aria-labelledby={titleId} onCancel={onCancel} onClick={onClick}>
      {open && (
        <div
          data-dialog-panel=""
          tabIndex={-1}
          className={cx(css.panel, tall && css.tall, divided && css.divided, className)}
          style={{ width: px }}
        >
          <div className={css.head}>
            {eyebrow != null && <div className={css.eyebrow}>{eyebrow}</div>}
            <div className={css.titleRow}>
              <h2 id={titleId} className={css.title}>
                {title}
              </h2>
              {headExtra}
            </div>
            {subtitle != null && <div className={css.subtitle}>{subtitle}</div>}
          </div>
          {children != null && <div className={cx(css.body, bodyClassName)}>{children}</div>}
          {(actions != null || footerStart != null) && (
            // 点底部操作后，若表单里出现了出错字段（前端校验或后端 422），滚到并聚焦第一个（对比实验第 2 条、P1）。
            // 取消、成功（弹窗已关）时没有出错字段，落空即无操作；范围限这个弹窗。
            <div className={css.foot} onClickCapture={() => focusFirstError(ref.current ?? undefined)}>
              {footerStart}
              <span className={css.grow} />
              {actions}
            </div>
          )}
        </div>
      )}
    </dialog>
  )
}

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
