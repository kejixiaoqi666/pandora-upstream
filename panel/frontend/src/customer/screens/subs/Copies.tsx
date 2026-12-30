import { useDragControls } from 'motion/react'
import { Reorder } from 'motion/react-m'
import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { DUR, EASE } from '@/lib/motion'
import { cn } from '@/lib/utils'
import { copyTabText } from '../common/card-text'
import type { Naming } from '../common/purchase'
import type { Subscription } from '../common/subscriptions'
import { movedTo } from './logic'

/** 手指按住多久算「拿起来」：短于它是点一下或滑动页面 */
const HOLD_MS = 350
/** 按住时手指挪开这么远就当作滑动（px） */
const SLOP = 8

interface CopiesProps {
  held: readonly Subscription[]
  naming: Naming
  selected: string
  onPick: (id: string) => void
  /** 拖着经过别的页签时的新顺序，还没松手 */
  onDrag: (ids: string[]) => void
  /** 定下新顺序：松手，或键盘挪了一格 */
  onDrop: (ids: string[], moved: string) => void
}

/**
 * 几份之间的页签。鼠标按住直接拖、手指长按后拖、键盘 Alt+←/→ 都能换顺序；
 * 不想拖的用卡片下面「排到最前」那一行。一行放不下就换行，不横着滑：滑出去的那几份看不见，也不知道还有。
 */
export function Copies({ held, naming, selected, onPick, onDrag, onDrop }: CopiesProps) {
  const [now, setNow] = useState(() => new Date())
  // 正拿着的那一份；换位的滑动只在拿着和刚换完顺序时播，页面别处变化让整排挪动时不播
  const [lifted, setLifted] = useState<string | null>(null)
  const ids = held.map((s) => s.id)
  const order = ids.join()
  const [settled, setSettled] = useState(order)

  useEffect(() => {
    const timer = setInterval(() => setNow(new Date()), 30_000)
    return () => clearInterval(timer)
  }, [])

  useEffect(() => {
    const timer = setTimeout(() => setSettled(order), DUR.slow * 1000)
    return () => clearTimeout(timer)
  }, [order])

  const onKey = (e: KeyboardEvent, id: string) => {
    const at = ids.indexOf(id)
    const step = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? -1 : 0
    // 空格原本会被 Reorder 当成「拿起来」；页签一聚焦就已经选中，按空格没有别的事要做
    if (!step && e.key !== 'Home' && e.key !== 'End' && e.key !== ' ') return
    e.preventDefault()
    if (e.key === ' ') return
    if (e.altKey) {
      const next = movedTo(ids, id, step ? at + step : e.key === 'Home' ? 0 : ids.length - 1)
      if (next) onDrop(next, id)
      return
    }
    const to = ids[step ? (at + step + ids.length) % ids.length : e.key === 'Home' ? 0 : ids.length - 1]!
    onPick(to)
    document.getElementById(`tab-${to}`)?.focus({ preventScroll: true })
  }

  return (
    <Reorder.Group
      as="div"
      role="tablist"
      aria-label="你的几份"
      data-slot="copies"
      values={ids}
      onReorder={onDrag}
      className="-mx-3 -mt-2 mb-5 flex flex-wrap gap-y-1"
    >
      {held.map((s) => (
        <Tab
          key={s.id}
          sub={s}
          name={naming.sn(s)}
          now={now}
          selected={s.id === selected}
          lifted={s.id === lifted}
          slide={lifted !== null || settled !== order}
          onLift={(on) => setLifted(on ? s.id : null)}
          onPick={() => onPick(s.id)}
          onKeyDown={(e) => onKey(e, s.id)}
          onDropped={() => onDrop(ids, s.id)}
        />
      ))}
    </Reorder.Group>
  )
}

function Tab(props: {
  sub: Subscription
  name: string
  now: Date
  selected: boolean
  lifted: boolean
  slide: boolean
  onLift: (on: boolean) => void
  onPick: () => void
  onKeyDown: (e: KeyboardEvent) => void
  onDropped: () => void
}) {
  const { sub, name, now, selected, lifted, slide, onLift, onPick, onKeyDown, onDropped } = props
  const controls = useDragControls()
  const el = useRef<HTMLButtonElement>(null)
  // 手指按住够久、已经拿起来：这之后手指的移动是拖页签，不是滑动页面
  const holding = useRef(false)
  const release = useRef<() => void>(() => {})

  useEffect(() => {
    const node = el.current
    // React 挂的 touchmove 是被动的，拦不住浏览器滑动，要自己挂
    const block = (e: TouchEvent) => {
      if (holding.current) e.preventDefault()
    }
    node?.addEventListener('touchmove', block, { passive: false })
    return () => {
      node?.removeEventListener('touchmove', block)
      release.current()
    }
  }, [])

  const onPointerDown = (e: PointerEvent<HTMLButtonElement>) => {
    if (e.button !== 0) return
    if (e.pointerType !== 'touch') return controls.start(e)
    const { nativeEvent, clientX, clientY } = e
    const timer = setTimeout(() => {
      holding.current = true
      onLift(true)
      controls.start(nativeEvent)
    }, HOLD_MS)
    const onMove = (m: globalThis.PointerEvent) => {
      if (!holding.current && Math.hypot(m.clientX - clientX, m.clientY - clientY) > SLOP) end()
    }
    const end = () => {
      clearTimeout(timer)
      if (holding.current) onLift(false)
      holding.current = false
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', end)
      window.removeEventListener('pointercancel', end)
      release.current = () => {}
    }
    release.current = end
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', end)
    window.addEventListener('pointercancel', end)
  }

  const { text, warn } = copyTabText(sub, now)

  return (
    <Reorder.Item
      as="button"
      ref={el}
      value={sub.id}
      type="button"
      role="tab"
      id={`tab-${sub.id}`}
      aria-selected={selected}
      aria-controls={`copy-${sub.id}`}
      aria-keyshortcuts="Alt+ArrowLeft Alt+ArrowRight"
      tabIndex={selected ? 0 : -1}
      layout="position"
      transition={{ layout: slide ? { duration: DUR.base, ease: EASE.standard } : { duration: 0 } }}
      dragListener={false}
      dragControls={controls}
      dragTransition={{ bounceStiffness: 700, bounceDamping: 50 }}
      onPointerDown={onPointerDown}
      onDragStart={() => onLift(true)}
      onDragEnd={() => {
        onLift(false)
        onDropped()
      }}
      onContextMenu={(e) => holding.current && e.preventDefault()}
      onClick={onPick}
      onKeyDown={onKeyDown}
      className={cn(
        'group relative flex max-w-full flex-none cursor-pointer flex-col gap-1 rounded-lg px-3 pt-2 pb-2.5 text-left text-label whitespace-nowrap text-muted-foreground outline-none select-none [-webkit-touch-callout:none]',
        'transition-[background-color,box-shadow] duration-(--motion-dur-fast) focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset',
        lifted && 'cursor-grabbing bg-card shadow-(--shadow-segment)',
      )}
    >
      <b className={cn('truncate font-semibold transition-colors group-hover:text-foreground', selected && 'text-foreground')}>{name}</b>{' '}
      <small className={cn('text-label', warn && 'text-warn')}>{text}</small>
      <span aria-hidden="true" className={cn('absolute inset-x-3 bottom-0 h-0.5 bg-(--link) transition-opacity', selected ? 'opacity-100' : 'opacity-0')} />
    </Reorder.Item>
  )
}
