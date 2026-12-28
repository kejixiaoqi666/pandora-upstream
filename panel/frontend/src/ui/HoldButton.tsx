import { useCallback, useEffect, useId, useRef, useState, useSyncExternalStore, type KeyboardEvent, type MouseEvent, type PointerEvent } from 'react'
import { trimDecimals } from '../core/format'
import { HOLD_CONFIRM_MS } from '../styles/design-tokens'
import { Button, type ButtonSize, type ButtonVariant } from './Button'
import { cx } from './cx'
import css from './HoldButton.module.css'
import { IconCheck } from './icons'

// ---------------------------------------------------------------------------
// 长按确认按钮：不可撤销的操作（删除、注销、吊销、作废）统一用它，可撤销的不用。
// - 指针：按住，进度走满 HOLD_CONFIRM_MS（1.2 秒）才执行；中途松开、滑出按钮、被系统取消，进度退回 0。
// - 键盘：聚焦后按住空格或回车同样计时，松开取消；系统的按键连发不算多次。
// - 单击（指针按下就松开、没按满）：按钮文字换成「按住 1.2 秒确认」NUDGE_MS（2 秒），读屏也读一遍；再按下即复原。
// - 读屏与其他辅助技术：它们发出的点击没有「按住」的过程（click 的 detail 为 0），改成两次点击：
//   第一次按钮变成 confirmAgainLabel 并读出来，第二次才执行；10 秒内不点第二次、或焦点离开，就复原。
// - 减少动效：系统开了「减少动态效果」时进度分四段跳，不做连续填充。
// - 执行：onConfirm 返回 Promise 时按钮转圈；成功后停在「完成」（打勾、不能再点）；
//   失败退回初始状态，错误由调用方显示（DangerConfirm 把它留在弹窗里）。按满只触发一次。
// ---------------------------------------------------------------------------

type Phase = 'idle' | 'holding' | 'armed' | 'running' | 'done'

export interface HoldButtonProps {
  /** 按钮文字写结果，如「按住删除」 */
  children: string
  /** 读屏两次确认时第一次点击后的文字，如「再点一次确认删除」 */
  confirmAgainLabel?: string
  /** 执行成功后的文字，如「已删除」 */
  doneLabel?: string
  onConfirm: () => void | Promise<void>
  /** 外部的执行中（如调用方自己在提交）：转圈、不能按 */
  busy?: boolean
  disabled?: boolean
  variant?: Extract<ButtonVariant, 'danger' | 'primary'>
  size?: ButtonSize
  block?: boolean
  /** 不传时跟随系统的「减少动态效果」 */
  reducedMotion?: boolean
  /** 演示用：把进度冻结在 0–1 之间的某处，不响应按压。只给 Storybook 画「按住中」的样子 */
  previewProgress?: number
  className?: string
}

const KEYS = new Set([' ', 'Enter'])
const ARMED_MS = 10_000
const NUDGE_MS = 2_000
const seconds = trimDecimals(HOLD_CONFIRM_MS / 1000, 1)
const nudgeLabel = `按住 ${seconds} 秒确认`
const STEPS = 4

const reducedQuery = '(prefers-reduced-motion: reduce)'
function subscribeReduced(onChange: () => void) {
  if (typeof window === 'undefined' || !window.matchMedia) return () => {}
  const mq = window.matchMedia(reducedQuery)
  mq.addEventListener('change', onChange)
  return () => mq.removeEventListener('change', onChange)
}
const systemReduced = () => typeof window !== 'undefined' && !!window.matchMedia?.(reducedQuery).matches

export function HoldButton({
  children,
  confirmAgainLabel = '再点一次确认',
  doneLabel = '已完成',
  onConfirm,
  busy = false,
  disabled = false,
  variant = 'danger',
  size = 'dialog',
  block = false,
  reducedMotion,
  previewProgress,
  className,
}: HoldButtonProps) {
  const [phase, setPhaseState] = useState<Phase>('idle')
  const [progress, setProgress] = useState(0)
  const [announcement, setAnnouncement] = useState('')
  const [nudge, setNudge] = useState(false)
  const nudgeTimer = useRef(0)
  const phaseRef = useRef<Phase>('idle')
  const frame = useRef(0)
  const armedTimer = useRef(0)
  const hintId = useId()
  const reducedSystem = useSyncExternalStore(subscribeReduced, systemReduced, () => false)
  const reduced = reducedMotion ?? reducedSystem
  const preview = previewProgress != null
  const inert = disabled || busy || preview

  const setPhase = useCallback((next: Phase) => {
    phaseRef.current = next
    setPhaseState(next)
  }, [])

  useEffect(
    () => () => {
      cancelAnimationFrame(frame.current)
      window.clearTimeout(armedTimer.current)
      window.clearTimeout(nudgeTimer.current)
    },
    [],
  )

  const run = useCallback(() => {
    if (phaseRef.current === 'running' || phaseRef.current === 'done') return
    cancelAnimationFrame(frame.current)
    window.clearTimeout(armedTimer.current)
    setProgress(1)
    setPhase('running')
    setAnnouncement('已确认，正在执行')
    let result: void | Promise<void>
    try {
      result = onConfirm()
    } catch {
      result = Promise.reject()
    }
    Promise.resolve(result).then(
      () => {
        setPhase('done')
        setAnnouncement('已完成')
      },
      () => {
        setPhase('idle')
        setProgress(0)
        setAnnouncement('')
      },
    )
  }, [onConfirm, setPhase])

  const start = () => {
    if (inert || phaseRef.current !== 'idle') return
    window.clearTimeout(nudgeTimer.current)
    setNudge(false)
    setPhase('holding')
    const t0 = performance.now()
    const tick = (now: number) => {
      if (phaseRef.current !== 'holding') return
      const p = Math.min(1, (now - t0) / HOLD_CONFIRM_MS)
      setProgress(p)
      if (p >= 1) run()
      else frame.current = requestAnimationFrame(tick)
    }
    frame.current = requestAnimationFrame(tick)
  }

  const release = () => {
    if (phaseRef.current !== 'holding') return
    cancelAnimationFrame(frame.current)
    setPhase('idle')
    setProgress(0)
  }

  const disarm = () => {
    if (phaseRef.current !== 'armed') return
    window.clearTimeout(armedTimer.current)
    setPhase('idle')
    setAnnouncement('')
  }

  const onPointerDown = (e: PointerEvent<HTMLButtonElement>) => {
    if (e.button !== 0) return
    // 触屏默认把指针捕获在按下的元素上，手指滑出也收不到 pointerleave；放掉捕获，滑出即松开
    if (e.currentTarget.hasPointerCapture?.(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId)
    start()
  }

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (!KEYS.has(e.key)) return
    // 拦住浏览器把回车 / 空格当成一次点击
    e.preventDefault()
    if (!e.repeat) start()
  }

  const onKeyUp = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (!KEYS.has(e.key)) return
    e.preventDefault()
    release()
  }

  const onClick = (e: MouseEvent<HTMLButtonElement>) => {
    if (inert || phaseRef.current === 'done') return
    // 指针点击（detail ≥ 1）由按住处理；没按满就松开（回到 idle）说明用户在单击，看得见地告诉他要按住
    if (e.detail !== 0) {
      if (phaseRef.current !== 'idle') return
      setNudge(true)
      setAnnouncement(nudgeLabel)
      window.clearTimeout(nudgeTimer.current)
      nudgeTimer.current = window.setTimeout(() => setNudge(false), NUDGE_MS)
      return
    }
    // detail 为 0 是辅助技术或脚本的激活，走两次确认
    if (phaseRef.current === 'armed') {
      run()
      return
    }
    if (phaseRef.current !== 'idle') return
    setPhase('armed')
    setAnnouncement(confirmAgainLabel)
    armedTimer.current = window.setTimeout(disarm, ARMED_MS)
  }

  const raw = preview ? Math.min(1, Math.max(0, previewProgress)) : progress
  const shown = reduced ? Math.floor(raw * STEPS) / STEPS : raw
  const visualPhase: Phase = preview ? 'holding' : phase

  return (
    <>
      <Button
        variant={variant}
        size={size}
        block={block}
        busy={busy || phase === 'running'}
        disabled={disabled}
        // 完成后不能再按，但不是「不可用」：不画成禁用的灰，由 aria-disabled 告诉读屏
        aria-disabled={phase === 'done' || undefined}
        className={cx(css.hold, reduced && css.stepped, className)}
        data-phase={visualPhase}
        aria-describedby={hintId}
        onPointerDown={onPointerDown}
        onPointerUp={release}
        onPointerLeave={release}
        onPointerCancel={release}
        onContextMenu={(e) => e.preventDefault()}
        onKeyDown={onKeyDown}
        onKeyUp={onKeyUp}
        onBlur={() => {
          release()
          disarm()
        }}
        onClick={onClick}
      >
        <span className={css.fill} style={{ transform: `scaleX(${shown})` }} aria-hidden="true" />
        <span className={css.bar} style={{ transform: `scaleX(${shown})` }} aria-hidden="true" />
        {reduced && (
          <span className={css.ticks} aria-hidden="true">
            {Array.from({ length: STEPS }, (_, i) => (
              <i key={i} />
            ))}
          </span>
        )}
        <span className={css.label}>
          <span className={css.text}>
            {phase === 'done' && <IconCheck size={15} />}
            {phase === 'armed' ? confirmAgainLabel : phase === 'done' ? doneLabel : nudge ? nudgeLabel : children}
          </span>
          {/* 占位：单击后文字换成比原来长的提示，按钮事先按它留好宽度，旁边的按钮不被挤走。字写在 CSS 的 content 里，不进无障碍名称和文本 */}
          <span className={css.sizer} data-text={nudgeLabel} aria-hidden="true" />
        </span>
      </Button>
      <span id={hintId} className={css.srOnly}>
        按住 {seconds} 秒确认；使用读屏时连点两次确认
      </span>
      <span role="status" className={css.srOnly}>
        {announcement}
      </span>
    </>
  )
}
