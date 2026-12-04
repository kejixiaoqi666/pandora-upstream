import { useCallback, useEffect, useLayoutEffect, useRef, type KeyboardEvent, type ReactNode } from 'react'
import { cx } from './cx'
import css from './Segmented.module.css'

export interface SegmentedOption<T extends string> {
  value: T
  label: ReactNode
}

export interface SegmentedProps<T extends string> {
  options: readonly SegmentedOption<T>[]
  value: T
  onChange: (value: T) => void
  label: string
  size?: 'md' | 'sm'
  className?: string
}

export function Segmented<T extends string>({ options, value, onChange, label, size = 'md', className }: SegmentedProps<T>) {
  const refs = useRef<(HTMLButtonElement | null)[]>([])
  const groupRef = useRef<HTMLDivElement>(null)
  const thumbRef = useRef<HTMLSpanElement>(null)
  const ready = useRef(false)

  const activeIndex = options.findIndex((o) => o.value === value)

  // 选中块（滑块）跟着选中项走：量出选中按钮的位置与大小，只用 transform 平移、尺寸直接设（不过渡宽高）。
  // 首次放置不带过渡，免得从 0 飞过来；后面换选中项才滑。缓动与时长走 --motion-*（不回弹，减少动效自动降时长）。
  const place = useCallback(() => {
    const group = groupRef.current
    const thumb = thumbRef.current
    const btn = refs.current[activeIndex]
    if (!group || !thumb || !btn) return
    thumb.style.width = `${btn.offsetWidth}px`
    thumb.style.height = `${btn.offsetHeight}px`
    thumb.style.transform = `translate(${btn.offsetLeft}px, ${btn.offsetTop}px)`
    if (!ready.current) {
      // 首帧放好后再打开过渡
      thumb.getBoundingClientRect()
      thumb.dataset.ready = 'true'
      ready.current = true
    }
  }, [activeIndex])

  useLayoutEffect(place, [place, options])

  useEffect(() => {
    const group = groupRef.current
    if (!group || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => place())
    ro.observe(group)
    return () => ro.disconnect()
  }, [place])

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const step = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? -1 : 0
    if (!step) return
    event.preventDefault()
    const current = options.findIndex((o) => o.value === value)
    const next = (current + step + options.length) % options.length
    onChange(options[next]!.value)
    refs.current[next]?.focus()
  }

  return (
    <div ref={groupRef} role="radiogroup" aria-label={label} className={cx(css.group, size === 'sm' && css.sm, className)} onKeyDown={onKeyDown}>
      <span ref={thumbRef} className={css.thumb} aria-hidden="true" />
      {options.map((o, i) => {
        const on = o.value === value
        return (
          <button
            key={o.value}
            ref={(el) => {
              refs.current[i] = el
            }}
            type="button"
            role="radio"
            aria-checked={on}
            tabIndex={on ? 0 : -1}
            className={cx(css.option, on && css.on)}
            onClick={() => onChange(o.value)}
          >
            <span className={css.label}>{o.label}</span>
            {/* 始终按加粗宽度占位：选中变粗时控件不变宽、不推动旁边 */}
            <span className={css.ghost} aria-hidden="true">
              {o.label}
            </span>
          </button>
        )
      })}
    </div>
  )
}
