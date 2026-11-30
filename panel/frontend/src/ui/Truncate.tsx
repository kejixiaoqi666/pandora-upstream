import { useLayoutEffect, useRef, useState } from 'react'
import { truncateMiddle } from '../core/format'
import { cx } from './cx'
import { Hint } from './Hint'
import css from './Truncate.module.css'

// ---------------------------------------------------------------------------
// 截断：单行，超出用省略号；ID、哈希这类从中间截（middle）。
// 截断了才能 Tab 聚焦，悬停与键盘聚焦都能看到全文；没截断就是普通文字。
// 数字、金额、状态不用它：那些列宽给够，不截。
// ---------------------------------------------------------------------------
export interface TruncateProps {
  text: string
  /** 从中间截，保留头 head、尾 tail 个字符（ID、哈希、令牌前缀） */
  middle?: boolean
  head?: number
  tail?: number
  /** 等宽字体（IP、域名、ID） */
  mono?: boolean
  className?: string
}

export function Truncate({ text, middle = false, head = 8, tail = 6, mono = false, className }: TruncateProps) {
  const ref = useRef<HTMLSpanElement>(null)
  const [overflowing, setOverflowing] = useState(false)

  // 末尾截断靠 CSS：量一下有没有放不下，放不下才给提示和停靠点
  useLayoutEffect(() => {
    const el = ref.current
    if (middle || !el || typeof ResizeObserver === 'undefined') return
    const measure = () => setOverflowing(el.scrollWidth > el.clientWidth + 1)
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [middle, text])

  if (middle) {
    const short = truncateMiddle(text, head, tail)
    if (short === text) return <span className={cx(mono && css.mono, className)}>{text}</span>
    return (
      <Hint text={text} focusable duplicate className={className}>
        <span className={cx(mono && css.mono)} aria-hidden="true">
          {short}
        </span>
        <span className={css.srOnly}>{text}</span>
      </Hint>
    )
  }

  return (
    <Hint text={text} focusable duplicate block off={!overflowing} className={className}>
      <span ref={ref} className={cx(css.truncate, mono && css.mono)}>
        {text}
      </span>
    </Hint>
  )
}
