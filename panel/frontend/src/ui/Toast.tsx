import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { AnimatePresence, useExitAnimation } from './presence'
import css from './Toast.module.css'

export type ToastTone = 'ok' | 'danger'

/** 提示条右侧的一个动作（「撤销」）：点了提示条立即收起，再跑回调 */
export interface ToastAction {
  label: string
  onClick: () => void
}

export interface ToastOptions {
  action?: ToastAction
}

interface ToastItem {
  id: number
  message: ReactNode
  tone: ToastTone
  action?: ToastAction
}

type ToastFn = (message: ReactNode, tone?: ToastTone, options?: ToastOptions) => void

const ToastContext = createContext<ToastFn | null>(null)

const DURATION_MS = 2600
/** 带动作的提示停得久一点，给人反应的时间 */
const ACTION_DURATION_MS = 6000

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([])
  const nextId = useRef(1)
  const host = useRef<HTMLDivElement>(null)
  const timers = useRef(new Set<number>())

  const toast = useCallback<ToastFn>((message, tone = 'ok', options) => {
    const id = nextId.current++
    setItems((list) => [...list, { id, message, tone, action: options?.action }])
    const timer = window.setTimeout(() => {
      timers.current.delete(timer)
      setItems((list) => list.filter((t) => t.id !== id))
    }, options?.action ? ACTION_DURATION_MS : DURATION_MS)
    timers.current.add(timer)
  }, [])

  const dismiss = useCallback((id: number) => setItems((list) => list.filter((t) => t.id !== id)), [])

  // 顶层（top layer）里后进者在上：<dialog> 用 showModal() 打开后会盖住普通元素，
  // 所以每次有新提示都先收起再展开容器，把它排到最上面
  useEffect(() => {
    const el = host.current
    if (!el || typeof el.showPopover !== 'function') return
    // 最后一条收起时等它的退出动画播完再收容器（见下面 AnimatePresence 的 onExitComplete）
    if (items.length === 0) return
    if (el.matches(':popover-open')) el.hidePopover()
    el.showPopover()
  }, [items])

  useEffect(() => {
    const pending = timers.current
    return () => pending.forEach((t) => window.clearTimeout(t))
  }, [])

  const value = useMemo(() => toast, [toast])

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div ref={host} popover="manual" className={css.host} role="status" aria-live="polite">
        {/* 到时收起时先淡出（--motion-dur-exit），不是一下没了 */}
        <AnimatePresence
          initial={false}
          onExitComplete={() => {
            const el = host.current
            if (el && el.childElementCount === 0 && typeof el.hidePopover === 'function' && el.matches(':popover-open')) el.hidePopover()
          }}
        >
          {items.map((t) => (
            <ToastView key={t.id} item={t} onDismiss={dismiss} />
          ))}
        </AnimatePresence>
      </div>
    </ToastContext.Provider>
  )
}

function ToastView({ item: t, onDismiss }: { item: ToastItem; onDismiss: (id: number) => void }) {
  const ref = useRef<HTMLDivElement>(null)
  useExitAnimation(ref)
  return (
    <div ref={ref} className={css.toast}>
      <span className={t.tone === 'ok' ? css.dotOk : css.dotDanger} aria-hidden="true" />
      <span>{t.message}</span>
      {t.action && (
        <button
          type="button"
          className={css.action}
          onClick={() => {
            onDismiss(t.id)
            t.action?.onClick()
          }}
        >
          {t.action.label}
        </button>
      )}
    </div>
  )
}

export function useToast(): ToastFn {
  const toast = useContext(ToastContext)
  if (!toast) throw new Error('useToast must be used inside <ToastProvider>')
  return toast
}
