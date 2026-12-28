import { useEffect, useRef, type MouseEvent, type PointerEvent, type SyntheticEvent } from 'react'

/**
 * 点遮罩关闭：按下和松开都落在遮罩（<dialog> 自身）上才算。
 * 只看 click 不够：在面板里按下拖选文字、到面板外松开，click 会派给两者的共同祖先 <dialog>，
 * 看起来就像点了遮罩，弹窗跟着关掉、没保存的内容丢了。
 */
export function useBackdropDismiss(close: () => void) {
  const downOnBackdrop = useRef(false)
  return {
    onPointerDown: (event: PointerEvent<HTMLDialogElement>) => {
      downOnBackdrop.current = event.target === event.currentTarget
    },
    onClick: (event: MouseEvent<HTMLDialogElement>) => {
      const fromBackdrop = downOnBackdrop.current
      downOnBackdrop.current = false
      if (fromBackdrop && event.target === event.currentTarget) close()
    },
  }
}

export function useModalDialog(open: boolean, onClose: () => void, dismissible: boolean) {
  const ref = useRef<HTMLDialogElement>(null)
  const backdrop = useBackdropDismiss(() => {
    if (dismissible) onClose()
  })

  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    if (open && !dialog.open) {
      dialog.showModal()
      // 初始焦点：浏览器默认落在第一个可聚焦元素上（常是「取消」），而且会画出键盘焦点圈。
      // 改成落在调用方标了 data-autofocus 的元素（如密码框），否则落在面板本身。
      const target = dialog.querySelector<HTMLElement>('[data-autofocus]') ?? dialog.querySelector<HTMLElement>('[data-dialog-panel]')
      target?.focus()
    }
    if (!open && dialog.open) dialog.close()
  }, [open])

  // 连按 Esc、中间没有别的操作时，浏览器会跳过 cancel 直接关掉 <dialog>，拦不住：
  // 关掉了而调用方还以为开着，弹窗就再也打不开。能关的补报一次，不能关的（提交中、有没保存的内容）重新打开
  useEffect(() => {
    const dialog = ref.current
    if (!dialog || !open) return
    const onNativeClose = (event: Event) => {
      if (event.target !== dialog || dialog.open) return
      if (dismissible) return onClose()
      dialog.showModal()
      dialog.querySelector<HTMLElement>('[data-dialog-panel]')?.focus()
    }
    dialog.addEventListener('close', onNativeClose)
    return () => dialog.removeEventListener('close', onNativeClose)
  }, [open, onClose, dismissible])

  // 卸载时如果还开着，关掉它，否则页面会一直处于 inert
  useEffect(() => {
    const dialog = ref.current
    return () => {
      if (dialog?.open) dialog.close()
    }
  }, [])

  return {
    ref,
    // Esc：浏览器默认会直接关闭 <dialog>，这里拦下来交给调用方决定（受控）
    onCancel: (event: SyntheticEvent<HTMLDialogElement>) => {
      event.preventDefault()
      if (dismissible) onClose()
    },
    // <dialog> 铺满视口，面板之外的区域就是遮罩：点在 dialog 自身上即点在遮罩上
    ...backdrop,
  }
}
