import type { UseQueryResult } from '@tanstack/react-query'
import { useMemo, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { formatBytes, localDate } from '../../core/format'
import { useNow } from '../../core/useNow'
import { QueryView, Skeleton } from '../../ui'
import { chartView, rangeText, type TrafficPeriod } from './model'
import { RangeDates } from './PeriodPicker'
import type { NodeTraffic } from './schemas'

const PLOT = 'relative min-h-50 flex-1'

/** 一段时间的流量：起止（自定义时是两个日期框）、合计、按小时 / 天 / 月的柱。加载、没有数据时一样高 */
export function TrafficChart({
  query,
  period,
  onPeriod,
  quiet = false,
  compare,
  className,
}: {
  query: UseQueryResult<NodeTraffic>
  period: TrafficPeriod
  onPeriod: (next: TrafficPeriod) => void
  /** 合计不用大字：页面上别处已经写了主数字 */
  quiet?: boolean
  /** 日均后面：跟上一段比 */
  compare?: ReactNode
  className?: string
}) {
  const { data } = query
  const today = localDate(useNow())
  const view = useMemo(() => (data ? chartView(data, today) : null), [data, today])
  const failed = query.isError && !data

  return (
    <div className={cn('flex min-w-0 flex-col', className)}>
      <div className="flex min-h-8 items-center text-label text-muted-foreground tabular-nums">
        {period.period === 'custom' && period.from && period.to ? (
          <RangeDates from={period.from} to={period.to} onChange={onPeriod} />
        ) : (
          <span>{data && !query.isPlaceholderData ? rangeText(data) : ' '}</span>
        )}
      </div>
      {failed ? (
        <QueryView query={query} empty={null}>{() => null}</QueryView>
      ) : (
        <div className={cn('flex flex-1 flex-col transition-opacity duration-(--motion-dur-fast)', query.isPlaceholderData && 'opacity-60')}>
          <div className="mt-2 flex min-h-8 flex-wrap items-baseline gap-x-4 gap-y-1 text-label text-muted-foreground tabular-nums">
            {data && (
              <>
                <b className={cn('text-foreground', quiet ? 'text-body font-semibold' : 'text-figure')}>{formatBytes(data.total_bytes)}</b>
                {view?.average != null && <span>日均 {view.average}</span>}
                {compare}
                <span className="ml-auto inline-flex flex-wrap gap-x-4 max-sm:ml-0">
                  <Legend className="bg-chart-1" label="下行" value={data.download_bytes} />
                  <Legend className="bg-chart-2" label="上行" value={data.upload_bytes} />
                </span>
              </>
            )}
          </div>
          {!data || !view ? (
            <div className="flex flex-1 flex-col pt-4" role="status" aria-label="加载中" aria-busy="true">
              <div className={PLOT}>
                <Skeleton height="100%" className="absolute inset-0" />
              </div>
              <div className="mt-2 text-label">&nbsp;</div>
            </div>
          ) : (
            <Bars data={data} view={view} />
          )}
        </div>
      )}
    </div>
  )
}

function Legend({ className, label, value }: { className: string; label: string; value: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <i className={cn('size-2.5 rounded-[2px]', className)} aria-hidden="true" />
      {label} {formatBytes(value)}
    </span>
  )
}

function Bars({ data, view }: { data: NodeTraffic; view: ReturnType<typeof chartView> }) {
  const [hover, setHover] = useState<number | null>(null)
  const { bars } = view
  const n = bars.length
  const active = hover !== null ? bars[hover] : undefined
  const empty = data.total_bytes === '0'

  const onPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    if (n > 0 && rect.width > 0) setHover(Math.max(0, Math.min(n - 1, Math.floor(((e.clientX - rect.left) / rect.width) * n))))
  }
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') return setHover(null)
    if (n === 0 || (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight')) return
    e.preventDefault()
    const step = e.key === 'ArrowRight' ? 1 : -1
    setHover((i) => (i === null ? n - 1 : Math.max(0, Math.min(n - 1, i + step))))
  }
  const centre = hover === null ? 0 : ((hover + 0.5) / n) * 100

  return (
    <div className="flex flex-1 flex-col pt-4">
      <div className={PLOT}>
        {view.labels.map((label, i) => (
          <div key={i} className="pointer-events-none absolute inset-x-0 flex -translate-y-1/2 items-center" style={{ top: `${(i / (view.labels.length - 1)) * 100}%` }}>
            <span className="w-14 flex-none text-label text-muted-foreground tabular-nums">{empty && i < view.labels.length - 1 ? '' : label}</span>
            <span className="flex-1 border-t border-border" />
          </div>
        ))}
        {empty ? (
          <div className="absolute inset-0 flex flex-col items-center justify-center gap-1 pl-14 text-center">
            <span className="bg-card px-2 text-body">{data.since === null ? '还没有流量' : '这段时间没有流量'}</span>
            {data.since === null && <span className="bg-card px-2 text-label text-muted-foreground">节点上线并有用户连接后开始记录</span>}
          </div>
        ) : (
          <div
            className="absolute inset-y-0 right-0 left-14 flex cursor-crosshair touch-pan-y outline-offset-2 outline-ring focus-visible:outline-2"
            tabIndex={0}
            role="img"
            aria-label={`${rangeText(data)}的流量走势，左右方向键逐个查看`}
            onPointerMove={onPointerMove}
            onPointerLeave={() => setHover(null)}
            onKeyDown={onKeyDown}
            onBlur={() => setHover(null)}
          >
            {bars.map((b, i) => (
              <span key={b.at} className={cn('flex h-full min-w-0 flex-1 flex-col items-center justify-end', i === hover && 'bg-sunken', b.partial && '*:opacity-45')} aria-hidden="true">
                <span className="w-[72%] max-w-12 flex-none rounded-t-[2px] bg-chart-2" style={{ height: `${b.upPct}%` }} />
                <span className="w-[72%] max-w-12 flex-none bg-chart-1" style={{ height: `${b.downPct}%` }} />
              </span>
            ))}
            {active && (
              <span
                className="pointer-events-none absolute top-0 z-10 rounded-md bg-popover px-2 py-1 text-label whitespace-nowrap text-muted-foreground tabular-nums shadow-[var(--popover-shadow)]"
                // 气泡贴着柱子走，到两头时不出图框
                style={{ left: `${centre}%`, transform: `translateX(-${centre}%)` }}
                aria-hidden="true"
              >
                <b className="block font-semibold text-popover-foreground">{active.label}</b>
                {active.detail}
              </span>
            )}
          </div>
        )}
      </div>
      <div className="mt-2 flex justify-between pl-14 text-label text-muted-foreground tabular-nums">
        {view.axis.length === 0 ? <span>&nbsp;</span> : view.axis.map((t) => <span key={t}>{t}</span>)}
      </div>
      <span className="sr-only" aria-live="polite">
        {active ? `${active.label}，${active.detail}` : ''}
      </span>
    </div>
  )
}
