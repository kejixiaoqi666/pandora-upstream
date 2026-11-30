import { useId, useRef, type ReactNode } from 'react'
import { cx } from './cx'
import css from './Hint.module.css'

// ---------------------------------------------------------------------------
// 悬停提示（内部件，不从 index 导出）：显示规范里「城市与英文全称放悬停」「完整时间放悬停」
// 「截断的全文悬停与键盘聚焦都能看到」都用它。
// 提示是 popover="manual"，推到顶层显示，不被 overflow 裁掉；Esc 收起（WCAG 1.4.13）。
// 提示文字同时经 aria-describedby 给读屏，不依赖它显示出来。
// ---------------------------------------------------------------------------
export interface HintProps {
  text: ReactNode
  children: ReactNode
  /** 能用 Tab 聚焦（截断的文字要）；只靠悬停的补充信息不加，免得表格里多出一排停靠点 */
  focusable?: boolean
  /** 提示是可见文字的全文副本时传 true：读屏已经读到全文，不再重复描述 */
  duplicate?: boolean
  /** 占满父级宽度（包住要截断的块级文字时用，否则内容按自身宽度排、永远不溢出） */
  block?: boolean
  /** 不提示：只保留同样的外层结构（截断组件按内容是否放得下切换，结构不变才不会来回跳） */
  off?: boolean
  className?: string
}

const GAP = 6

export function Hint({ text, children, focusable = false, duplicate = false, block = false, off = false, className }: HintProps) {
  const id = useId()
  const anchor = useRef<HTMLSpanElement>(null)
  const tip = useRef<HTMLSpanElement>(null)

  const show = () => {
    const a = anchor.current
    const t = tip.current
    if (!a || !t || typeof t.showPopover !== 'function' || t.matches(':popover-open')) return
    t.showPopover()
    const box = a.getBoundingClientRect()
    const width = t.offsetWidth
    const height = t.offsetHeight
    const left = Math.max(GAP, Math.min(box.left, window.innerWidth - width - GAP))
    const below = box.bottom + GAP
    const top = below + height > window.innerHeight - GAP ? box.top - height - GAP : below
    t.style.left = `${left}px`
    t.style.top = `${Math.max(GAP, top)}px`
  }
  const hide = () => {
    const t = tip.current
    if (t && typeof t.hidePopover === 'function' && t.matches(':popover-open')) t.hidePopover()
  }

  if (off) return <span className={cx(css.anchor, block && css.block, className)}>{children}</span>

  return (
    <span
      ref={anchor}
      className={cx(css.anchor, block && css.block, className)}
      tabIndex={focusable ? 0 : undefined}
      aria-describedby={duplicate ? undefined : id}
      onPointerEnter={show}
      onPointerLeave={hide}
      onFocus={show}
      onBlur={hide}
      onKeyDown={(e) => {
        if (e.key === 'Escape') hide()
      }}
    >
      {children}
      <span ref={tip} id={id} popover="manual" role="tooltip" aria-hidden={duplicate || undefined} className={css.tip}>
        {text}
      </span>
    </span>
  )
}
