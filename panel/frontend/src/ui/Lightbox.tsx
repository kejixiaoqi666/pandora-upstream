import { Cancel01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { type ReactNode } from 'react'
import css from './Lightbox.module.css'
import { AnimatePresence, useExitAnimation } from './presence'
import { useModalDialog } from './useModalDialog'

export interface LightboxProps {
  open: boolean
  onClose: () => void
  /** 这一层的名字（读屏用），如「工单图片」 */
  label: string
  /** 要看的那张图（或它的加载占位）；尺寸由调用方的样式定，不要超过视口 */
  children?: ReactNode
}

/**
 * 看图层：遮罩上只有一张图，没有标题、没有框。点图以外的地方、按 Esc 或右上角的 × 关掉。
 * 12-24 之前工单里看图用的是带标题「查看图片」和尺寸说明的弹窗，xiaobai：直接打开就是一张图更好。
 * 关闭照 Modal：先播退出动画再卸载。
 */
export function Lightbox(props: LightboxProps) {
  return <AnimatePresence>{props.open && <LightboxDialog {...props} />}</AnimatePresence>
}

function LightboxDialog({ onClose, label, children }: LightboxProps) {
  const { ref, onCancel, onPointerDown, onClick } = useModalDialog(true, onClose, true)
  useExitAnimation(ref)
  return (
    <dialog ref={ref} className={css.overlay} aria-label={label} onCancel={onCancel} onPointerDown={onPointerDown} onClick={onClick}>
      <div data-dialog-panel="" tabIndex={-1} className={css.frame}>
        {children}
      </div>
      <button type="button" className={css.close} aria-label="关闭" onClick={onClose}>
        <HugeiconsIcon icon={Cancel01Icon} size={18} aria-hidden="true" />
      </button>
    </dialog>
  )
}
