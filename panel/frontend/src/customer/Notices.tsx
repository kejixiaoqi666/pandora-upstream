import { useEffect, useId, useRef, useState } from 'react'
import { formatMoney, relativeTime } from '../core/format'
import { href } from '../core/router'
import { Num, Sheet, cx } from './kit'
import { useAnnouncements, type Announcement } from './screens/common/announcements'
import { expiryNote, orderTitle, useOpenOrders } from './screens/common/orders'
import css from './Notices.module.css'

// 角落里的提醒（原「我的套餐」顶部横条）：待支付单在前、重要公告在后，叠成一摞小卡片。
// 桌面在侧栏账户按钮上方，手机浮在底部标签栏上方的右下角。
// - 「还有 N 条」展开全部；× 把整摞收成一颗「N 条提醒」小胶囊（本次会话记住），有新的一条时自动再摊开。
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

const local = () => window.localStorage
const session = () => window.sessionStorage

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
      <p className={css.eyebrow}>重要公告{reading?.published_at ? ` · ${relativeTime(reading.published_at)}` : ''}</p>
      <p className={css.annBody}>{reading?.body}</p>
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

  const rootClass = cx(css.root, placement === 'side' ? css.side : css.float)

  // 收起：每一条都在收起时的那一摞里才算收着，来了新的一条就再摊开
  if (keys.every((k) => parked.includes(k))) {
    return (
      <div className={rootClass} data-notices={placement}>
        <button type="button" className={css.pill} onClick={() => park([])} aria-label={`展开提醒，共 ${count} 条`}>
          {pending.length > 0 && <span className={cx(css.dot, css.dotWarn)} aria-hidden="true" />}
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
        <a className={css.main} href={href(`/orders/${o.id}`)}>
          <span className={css.what}>
            <span className={css.title}>{orderTitle(o)}</span>
            <Num className={css.amt}>{formatMoney(o.payable_amount)}</Num>
          </span>
          <small className={cx(css.why, css.warn)}>待支付 · {expiryNote(o.expires_at, now)}</small>
        </a>
      ),
      close: null as null | (() => void),
    })),
    ...critical.map((a) => ({
      key: `a:${a.id}`,
      main: (
        <button type="button" className={css.main} onClick={() => setReading(a)}>
          <span className={css.what}>
            <span className={css.title}>{a.title}</span>
          </span>
          <small className={cx(css.why, css.note)}>重要公告</small>
        </button>
      ),
      close: () => dismiss(a.id),
    })),
  ]

  const front = items[0]!

  return (
    <div ref={wrapRef} className={rootClass} data-notices={placement}>
      <div className={cx(css.deck, count > 1 && css.deckLayers)}>
        {count > 1 && <span className={css.layer} aria-hidden="true" />}
        {count > 2 && <span className={cx(css.layer, css.layer2)} aria-hidden="true" />}
        <div className={css.card}>
          {front.main}
          {count > 1 && (
            <button
              ref={moreRef}
              type="button"
              className={css.more}
              aria-expanded={open}
              aria-controls={open ? panelId : undefined}
              aria-label={`展开全部 ${count} 条提醒`}
              onClick={() => setOpen(true)}
            >
              还有 {count - 1} 条
            </button>
          )}
          <button type="button" className={css.x} aria-label="先收起提醒" onClick={() => park(keys)}>
            ×
          </button>
        </div>
      </div>

      {open && (
        <div id={panelId} className={css.panel} role="region" aria-label="全部提醒">
          <div className={css.panelHead}>
            <span>{count} 条提醒</span>
            <button
              type="button"
              className={css.textBtn}
              onClick={() => {
                setOpen(false)
                moreRef.current?.focus()
              }}
            >
              收起
            </button>
          </div>
          <ul className={css.list}>
            {items.map((it) => (
              <li key={it.key} className={cx(css.row, it.close && css.rowClosable)}>
                {it.main}
                {it.close && (
                  <button type="button" className={css.x} aria-label="不再提醒这条公告" onClick={it.close}>
                    ×
                  </button>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      {sheet}
    </div>
  )
}
