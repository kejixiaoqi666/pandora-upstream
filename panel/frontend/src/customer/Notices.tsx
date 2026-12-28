import { useEffect, useId, useRef, useState, type ComponentProps } from 'react'
import { formatMoney } from '../core/format'
import { href } from '../core/router'
import { Time } from '../ui'
import { cn } from '@/lib/utils'
import { Icon, Num, Sheet } from './kit'
import { useAnnouncements, type Announcement } from './screens/common/announcements'
import { expiryNote, orderTitle, useOpenOrders } from './screens/common/orders'

// 角落里的提醒：待支付单在前、重要公告在后。
// 桌面在侧栏账户按钮上方，是一张小卡片；手机是贴着底部标签栏的一条单行细条，只写最要紧的一句，点开看全部。
// - 「还有 N 条」展开全部；× 把它收成一颗「N 条提醒」小胶囊（本次会话记住），有新的一条时自动再摊开。
// - 公告能单条关掉（记在本机）；待支付单不能单条关，付掉、取消或超时才消失，免得挪到角落后被忽略。

const DISMISSED_KEY = 'pandora-customer-dismissed-announcements'
const PARKED_KEY = 'pandora-customer-notices-parked'

function readList(store: () => Storage, key: string): string[] {
  try {
    const v: unknown = JSON.parse(store().getItem(key) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

function writeList(store: () => Storage, key: string, list: string[]) {
  try {
    store().setItem(key, JSON.stringify(list))
  } catch {
    // 存储不可用时只在本页内存里记
  }
}

const RING = 'outline-none focus-visible:ring-3 focus-visible:ring-ring/50'
const MAIN = cn(RING, 'flex w-full min-w-0 cursor-pointer flex-col gap-0.5 rounded text-left text-foreground no-underline')
const FLOATING = 'bg-card shadow-[0_0_0_1px_var(--border),0_14px_30px_-18px_color-mix(in_srgb,var(--shade)_55%,transparent)]'
const TEXT_BUTTON = cn(RING, 'cursor-pointer rounded text-label font-semibold text-brand-ink')

function CloseButton({ label, className, onClick }: { label: string; className?: string; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-label={label}
      onClick={onClick}
      className={cn(RING, 'grid cursor-pointer place-items-center rounded-full text-body leading-none text-muted-foreground transition-colors hover:bg-foreground/[0.06] hover:text-foreground', className)}
    >
      ×
    </button>
  )
}

const local = () => window.localStorage
const session = () => window.sessionStorage

type OpenOrder = NonNullable<ReturnType<typeof useOpenOrders>['data']>['orders'][number]

export function Notices({ placement }: { placement: 'side' | 'float' }) {
  const [now, setNow] = useState(() => new Date())
  const [dismissed, setDismissed] = useState(() => readList(local, DISMISSED_KEY))
  const [parked, setParked] = useState(() => readList(session, PARKED_KEY))
  const [open, setOpen] = useState(false)
  const [reading, setReading] = useState<Announcement | null>(null)
  const wrapRef = useRef<HTMLDivElement>(null)
  const moreRef = useRef<HTMLButtonElement>(null)
  const panelId = useId()

  useEffect(() => {
    const timer = setInterval(() => setNow(new Date()), 30_000)
    return () => clearInterval(timer)
  }, [])

  // 展开时：点外面、Esc 收回（读公告的弹层开着时不算）
  useEffect(() => {
    if (!open || reading) return
    const onDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape') return
      setOpen(false)
      moreRef.current?.focus()
    }
    document.addEventListener('pointerdown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, reading])

  // 与外框侧栏的待支付数同一个查询（useOpenOrders 同键）
  const pending = useOpenOrders().data?.orders ?? []
  const critical = (useAnnouncements().data ?? []).filter((a) => a.severity === 'critical' && !dismissed.includes(a.id))

  const keys = [...pending.map((o) => `o:${o.id}`), ...critical.map((a) => `a:${a.id}`)]
  const count = keys.length

  const sheet = (
    <Sheet open={reading !== null} onClose={() => setReading(null)} title={reading?.title ?? ''}>
      <p className="mb-3 text-label text-muted-foreground">
        重要公告
        {reading?.published_at && (
          <>
            {' · '}
            <Time at={reading.published_at} now={now} />
          </>
        )}
      </p>
      <p className="text-body whitespace-pre-wrap text-foreground">{reading?.body}</p>
    </Sheet>
  )

  if (count === 0) return sheet

  const park = (list: string[]) => {
    setParked(list)
    writeList(session, PARKED_KEY, list)
  }
  const dismiss = (id: string) => {
    const next = [...dismissed.filter((d) => d !== id), id].slice(-50)
    setDismissed(next)
    writeList(local, DISMISSED_KEY, next)
  }

  const side = placement === 'side'
  // 手机：贴在底部标签栏（bottom 12 + 高 64）上方、和它同宽
  const rootClass = side ? 'relative mb-3' : 'fixed inset-x-3 bottom-[84px] z-19 flex flex-col items-end'

  // 收起：每一条都在收起时的那一摞里才算收着，来了新的一条就再摊开
  if (keys.every((k) => parked.includes(k))) {
    return (
      <div className={rootClass} data-notices={placement}>
        <button
          type="button"
          className={cn(RING, FLOATING, 'inline-flex h-9 cursor-pointer items-center gap-2 rounded-full px-4 text-label font-semibold')}
          onClick={() => park([])}
          aria-label={`展开提醒，共 ${count} 条`}
        >
          {pending.length > 0 && <span className="size-2 rounded-full bg-warn" aria-hidden="true" />}
          {count} 条提醒
        </button>
        {sheet}
      </div>
    )
  }

  const items = [
    ...pending.map((o) => ({
      key: `o:${o.id}`,
      main: (
        <a data-slot="notice" className={MAIN} href={href(`/orders/${o.id}`)}>
          <span className="flex items-baseline gap-2 text-label font-semibold">
            <span className="min-w-0 truncate group-data-[all]/notice:whitespace-normal">{orderTitle(o)}</span>
            <Num className="shrink-0">{formatMoney(o.payable_amount)}</Num>
          </span>
          <span className="text-label text-warn">待支付 · {expiryNote(o.expires_at, now)}</span>
        </a>
      ),
      close: null as null | (() => void),
    })),
    ...critical.map((a) => ({
      key: `a:${a.id}`,
      main: (
        <button type="button" className={MAIN} onClick={() => setReading(a)}>
          <span className="truncate text-label font-semibold group-data-[all]/notice:whitespace-normal">{a.title}</span>
          <span className="text-label text-muted-foreground">重要公告</span>
        </button>
      ),
      close: () => dismiss(a.id),
    })),
  ]

  const front = items[0]!

  const parkAll = () => park(keys)
  const openAll = {
    ref: moreRef,
    type: 'button' as const,
    'aria-expanded': open,
    'aria-controls': open ? panelId : undefined,
    'aria-label': `展开全部 ${count} 条提醒`,
    onClick: () => setOpen(true),
  }

  return (
    <div ref={wrapRef} className={rootClass} data-notices={placement} data-slot="notices">
      {side ? (
        <div className={cn(FLOATING, 'relative animate-enter rounded-2xl p-3')}>
          {/* × 只压在第一行右边：第二行（倒计时）用满整宽 */}
          <div className="[&_span:first-child]:pr-3">{front.main}</div>
          {count > 1 && (
            <button {...openAll} className={cn(TEXT_BUTTON, 'mt-2')}>
              还有 {count - 1} 条
            </button>
          )}
          <CloseButton label="先收起提醒" className="absolute top-2 right-2 size-6" onClick={parkAll} />
        </div>
      ) : (
        <NoticeBar pending={pending} critical={critical} now={now} openAll={count > 1 ? openAll : null} onRead={setReading} onPark={parkAll} />
      )}

      {open && (
        <div
          id={panelId}
          role="region"
          aria-label="全部提醒"
          className={cn(FLOATING, 'absolute inset-x-0 bottom-0 z-2 max-h-[calc(100dvh-140px)] animate-enter overflow-y-auto rounded-2xl p-1')}
        >
          <div className="flex items-center justify-between px-2 pt-3 pb-2 text-label text-muted-foreground">
            <span>{count} 条提醒</span>
            <button
              type="button"
              className={TEXT_BUTTON}
              onClick={() => {
                setOpen(false)
                moreRef.current?.focus()
              }}
            >
              收起
            </button>
          </div>
          <ul>
            {items.map((it) => (
              // data-all：展开后是看全部的，标题不截断
              <li key={it.key} data-all="" className={cn('group/notice relative rounded-xl px-2 py-2.5 transition-colors hover:bg-foreground/[0.04]', it.close && 'pr-11')}>
                {it.main}
                {it.close && <CloseButton label="不再提醒这条公告" className="absolute top-1.5 right-1.5 size-8" onClick={it.close} />}
              </li>
            ))}
          </ul>
        </div>
      )}
      {sheet}
    </div>
  )
}

/** 手机的单行细条：有待支付单时写「几笔待支付 · 还剩多久」，否则写公告标题。只有一条时点了直接去处理，多条时点开全部 */
function NoticeBar({
  pending,
  critical,
  now,
  openAll,
  onRead,
  onPark,
}: {
  pending: OpenOrder[]
  critical: Announcement[]
  now: Date
  openAll: ComponentProps<'button'> | null
  onRead: (a: Announcement) => void
  onPark: () => void
}) {
  const soonest = [...pending].sort((a, b) => (a.expires_at ?? '9').localeCompare(b.expires_at ?? '9'))[0]
  const more = pending.length + critical.length
  const line = cn(RING, 'flex h-11 min-w-0 flex-1 cursor-pointer items-center gap-2 rounded-l-xl pl-4 text-left text-label text-foreground no-underline')
  const content = (
    <>
      <span aria-hidden="true" className={cn('size-2 shrink-0 rounded-full', soonest ? 'bg-warn' : 'bg-destructive')} />
      <span className="min-w-0 flex-1 truncate font-semibold">
        {soonest ? (
          <>
            {pending.length} 笔待支付<span className="font-normal text-muted-foreground"> · {expiryNote(soonest.expires_at, now)}</span>
          </>
        ) : (
          critical[0]?.title
        )}
      </span>
      {openAll && (
        // 总数用角标（读屏在按钮名里读到「N 条提醒」）：写成「共 N 条」会把倒计时挤断
        <span className="flex shrink-0 items-center gap-1 text-muted-foreground">
          <span className="grid h-5 min-w-5 place-items-center rounded-full bg-foreground/[0.08] px-1.5 font-semibold text-foreground tabular-nums">{more}</span>
          <Icon name="chev" size={14} className="-rotate-90" />
        </span>
      )}
    </>
  )
  return (
    <div className={cn(FLOATING, 'flex w-full animate-enter items-center rounded-xl')}>
      {openAll ? (
        <button {...openAll} className={line}>
          {content}
        </button>
      ) : soonest ? (
        <a className={line} href={href(`/orders/${soonest.id}`)}>
          {content}
        </a>
      ) : (
        <button type="button" className={line} onClick={() => critical[0] && onRead(critical[0])}>
          {content}
        </button>
      )}
      <CloseButton label="先收起提醒" className="size-11 shrink-0" onClick={onPark} />
    </div>
  )
}
