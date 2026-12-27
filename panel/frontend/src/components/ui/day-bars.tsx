import { useState, type KeyboardEvent, type PointerEvent } from 'react'
import { cn } from '@/lib/utils'
import { formatMoney } from '@/core/format'

export interface DayBar {
  /** YYYY-MM-DD */
  date: string
  /** 这天的金额（分） */
  amount: number
  /** 选中这天时写在金额后面的明细 */
  detail: string
}

export interface DayBarsProps {
  days: readonly DayBar[]
  /** 柱子画的是什么钱：「扣款」「付款」 */
  what: string
  className?: string
  /** 柱区的高，缺省 h-24 */
  plotClassName?: string
}

/**
 * 每天一根柱的金额图，最后一天是今天。整个图是一个滑块：手指或鼠标划到哪天、键盘左右键换到哪天，上面一行就写那天的明细；
 * 没选时写合计。不给每根柱子一个按钮：手机上一根只有几像素宽，点不准，Tab 也要按三十下。
 */
export function DayBars({ days, what, className, plotClassName }: DayBarsProps) {
  const [at, setAt] = useState<number | null>(null)
  if (days.length === 0) return null
  const last = days.length - 1
  const peak = Math.max(1, ...days.map((d) => d.amount))
  const day = at === null ? null : days[at]
  const sum = formatMoney(days.reduce((n, d) => n + d.amount, 0))
  const span = `近 ${days.length} 天`
  const pick = (e: PointerEvent<HTMLDivElement>) => {
    const r = e.currentTarget.getBoundingClientRect()
    setAt(Math.min(last, Math.max(0, Math.floor(((e.clientX - r.left) / r.width) * days.length))))
  }
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const from = at ?? last
    const next = { ArrowLeft: from - 1, ArrowDown: from - 1, ArrowRight: from + 1, ArrowUp: from + 1, Home: 0, End: last }[e.key]
    if (next === undefined) return
    e.preventDefault()
    setAt(Math.min(last, Math.max(0, next)))
  }
  return (
    <figure data-slot="day-bars" className={cn('text-label', className)}>
      <figcaption className="flex min-h-12 flex-wrap content-start items-baseline gap-x-3 sm:min-h-6">
        {day ? (
          <>
            <b className="font-semibold tabular-nums">
              {dayText(day.date)} {what} {formatMoney(day.amount)}
            </b>
            <span className="text-muted-foreground tabular-nums">{day.detail}</span>
          </>
        ) : (
          <>
            <b className="font-semibold">
              {span}{what} {sum}
            </b>
            <span className="text-muted-foreground">划到某天看明细</span>
          </>
        )}
      </figcaption>
      <div
        role="slider"
        tabIndex={0}
        aria-label={`${span}每天${what}`}
        aria-valuemin={0}
        aria-valuemax={last}
        aria-valuenow={at ?? last}
        aria-valuetext={day ? `${dayText(day.date)}${what} ${formatMoney(day.amount)}，${day.detail}` : `合计 ${sum}`}
        className={cn(
          'mt-3 flex h-24 cursor-pointer touch-pan-y items-stretch rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-4 focus-visible:ring-offset-card',
          plotClassName,
        )}
        onPointerDown={pick}
        onPointerMove={pick}
        onPointerLeave={(e) => {
          // 手指抬起也算离开：留着选中的那天，不然看不成
          if (e.pointerType === 'mouse') setAt(null)
        }}
        onFocus={(e) => {
          if (e.currentTarget.matches(':focus-visible')) setAt((i) => i ?? last)
        }}
        onBlur={() => setAt(null)}
        onKeyDown={onKeyDown}
      >
        {days.map((d, i) => (
          <span key={d.date} aria-hidden="true" className="flex flex-1 items-end px-px sm:px-0.5">
            <span
              className={cn('w-full rounded-sm transition-opacity duration-(--motion-dur-fast)', d.amount > 0 ? 'bg-brand' : 'bg-sunken-2', at !== null && at !== i && 'opacity-35')}
              style={{ height: d.amount > 0 ? `${Math.max(4, (d.amount / peak) * 100)}%` : '3px' }}
            />
          </span>
        ))}
      </div>
      <div className="mt-1 flex justify-between text-muted-foreground tabular-nums">
        <span>{dayText(days[0]!.date)}</span>
        <span>今天</span>
      </div>
    </figure>
  )
}

const dayText = (date: string) => date.slice(5).replace('-', '/')
