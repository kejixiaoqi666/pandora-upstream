import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { DUR } from '@/lib/motion'
import { cn } from '@/lib/utils'
import { Icon, type IconName, Num } from '../../kit'

// ---------------------------------------------------------------------------
// 按月分组的记录列表：订单、迁移前的订单、余额记录、兑换过的卡长得一样。
// ---------------------------------------------------------------------------

export const LIST = 'divide-y divide-border overflow-hidden rounded-2xl border border-border bg-card'
export const ROW = 'flex w-full items-center gap-3 px-4 py-3 text-left text-foreground'
/** 能展开的行（新订单、迁移前的订单）与它右边的箭头 */
export const ORDER_ROW = cn(ROW, 'cursor-pointer outline-none transition-colors hover:bg-sunken focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:ring-inset')
export const CHEVRON = 'flex-none text-muted-foreground transition-transform duration-(--motion-dur-base)'
export const TEXT_BTN =
  'cursor-pointer rounded-sm py-2 text-label font-medium text-muted-foreground outline-none transition-colors hover:text-foreground focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-default disabled:opacity-60'

export function ListTitle({ children, aside }: { children: ReactNode; aside?: ReactNode }) {
  return (
    <div className="mb-3 flex items-baseline justify-between gap-3 px-1">
      <h2 className="m-0 text-heading">{children}</h2>
      {aside && <span className="text-label text-muted-foreground tabular-nums">{aside}</span>}
    </div>
  )
}

export function Month({ label, aside, children }: { label: string; aside?: string; children: ReactNode }) {
  return (
    <div>
      <div className="mb-2 flex justify-between gap-3 px-1 text-label text-muted-foreground tabular-nums">
        <span>{label}</span>
        {aside && <span>{aside}</span>}
      </div>
      <div className={LIST}>{children}</div>
    </div>
  )
}

/** 一行里的内容：图标、标题与小字、金额；外面套按钮（能展开）还是 div 由调用方定 */
export function RowContent({
  icon,
  iconClass,
  title,
  sub,
  amount,
  tag,
  muted = false,
}: {
  icon: IconName
  iconClass?: string
  title: string
  sub: string
  amount?: ReactNode
  tag?: ReactNode
  /** 没成的（已取消）整行压灰 */
  muted?: boolean
}) {
  return (
    <>
      <span aria-hidden="true" className={cn('grid size-9 flex-none place-items-center rounded-full bg-sunken text-muted-foreground', iconClass)}>
        <Icon name={icon} size={18} />
      </span>
      <span className="min-w-0 flex-1">
        <span className={cn('block text-body wrap-anywhere', muted ? 'text-muted-foreground' : 'font-medium')}>{title}</span>{' '}
        <small className="block text-label text-muted-foreground tabular-nums">{sub}</small>
      </span>
      {(amount || tag) && (
        <span className="flex flex-none flex-col items-end gap-1">
          <Num className={cn('text-body tabular-nums', muted ? 'text-muted-foreground' : 'font-semibold')}>{amount}</Num>
          {tag}
        </span>
      )}
    </>
  )
}

export function MoreButton({ children, busy = false, onClick }: { children: ReactNode; busy?: boolean; onClick: () => void }) {
  return (
    <button type="button" className={cn(TEXT_BTN, 'mx-auto block px-4 text-brand hover:text-brand hover:underline')} disabled={busy} onClick={onClick}>
      {busy ? '正在加载…' : children}
    </button>
  )
}

/** 列表的加载占位：一个月、几行，位置和加载完的一样；head 是列表上方一起占位的东西（订单页的筛选条） */
export function ListSkeleton({ rows, label, tag, iconClass, head }: { rows: number; label: string; tag?: ReactNode; iconClass?: string; head?: ReactNode }) {
  const list = (
    <Month label="2026 年 1 月">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className={ROW}>
          <RowContent icon="in" iconClass={iconClass} title="套餐名称 · 月付" sub="01-01 00:00" amount="¥00.00" tag={tag} />
        </div>
      ))}
    </Month>
  )
  return (
    <SkeletonOf label={label}>
      {head ? (
        <div className="space-y-6">
          {head}
          {list}
        </div>
      ) : (
        list
      )}
    </SkeletonOf>
  )
}

const LET_GO = ['wheel', 'touchmove', 'keydown', 'pointerdown'] as const

/** 点开一张时，上面开着的那张正在收起：每一帧收多少就滚回多少，刚点的那行留在手指下；用户自己一滚（滚轮、手指、键盘、拖滚动条）就放手 */
export function useSteadyRow(open: string | null | undefined) {
  const tapped = useRef<{ row: HTMLElement; top: number } | null>(null)
  useLayoutEffect(() => {
    const t = tapped.current
    tapped.current = null
    if (!t) return
    const until = performance.now() + DUR.slow * 2000
    let frame = 0
    const keep = () => {
      if (!t.row.isConnected) return
      window.scrollBy(0, t.row.getBoundingClientRect().top - t.top)
      if (performance.now() < until) frame = requestAnimationFrame(keep)
    }
    keep()
    const stop = () => cancelAnimationFrame(frame)
    for (const type of LET_GO) window.addEventListener(type, stop, { once: true, passive: true })
    return () => {
      stop()
      for (const type of LET_GO) window.removeEventListener(type, stop)
    }
  }, [open])
  return (row: HTMLElement) => {
    tapped.current = { row, top: row.getBoundingClientRect().top }
  }
}
