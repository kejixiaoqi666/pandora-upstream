import { useEffect, useId, type ReactNode } from 'react'
import { cx } from './cx'
import css from './Modal.module.css'
import { useModalDialog } from './useModalDialog'
import { focusFirstError } from './focus-error'
import { AnimatePresence, useExitAnimation } from './presence'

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

/**
 * 关闭时先播退出动画（--motion-dur-exit：用户端 180ms，后台与减少动态效果时为 0），
 * 播完才卸载、关掉 <dialog>；退出期间内容保持关之前的样子、不能再点
 */
export function Modal(props: ModalProps) {
  return <AnimatePresence>{props.open && <ModalDialog {...props} />}</AnimatePresence>
}

function ModalDialog({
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
  // 挂着就是开着：关闭由 AnimatePresence 卸载它，useModalDialog 卸载时关掉 <dialog>、把焦点还给点开它的按钮
  const { ref, onCancel, onPointerDown, onClick } = useModalDialog(true, onClose, dismissible)
  useExitAnimation(ref)
  // 打开时照旧居中，量下这时的顶边钉住：之后里面多一行报错、换一步，弹窗只往下长，正在点的控件不跟着上移。
  // 排在 useModalDialog 之后，它的 effect 先把 <dialog> 打开，这里才量得到位置；offsetTop 不含进场动画的位移
  useEffect(() => {
    const overlay = ref.current
    const panel = overlay?.querySelector<HTMLElement>('[data-dialog-panel]')
    if (!overlay || !panel) return
    overlay.style.setProperty('--modal-top', `${panel.offsetTop}px`)
    overlay.dataset.pinned = ''
  }, [ref])
  const titleId = useId()
  const px = `${resolveWidth(size)}px`

  return (
    <dialog ref={ref} className={css.overlay} aria-labelledby={titleId} onCancel={onCancel} onPointerDown={onPointerDown} onClick={onClick}>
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
    </dialog>
  )
}
