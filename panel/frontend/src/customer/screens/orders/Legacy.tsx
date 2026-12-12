import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Tag, useToast } from '../../../ui'
import { cx, Icon, IconDisc, Num, Rows, SectionTitle } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { shortDateTime } from '../common/orders'
import { LEGACY_BADGE, LEGACY_ICON, legacyLines, legacyTitle, useLegacyOrders, type LegacyOrder } from './legacy-data'
import css from './Orders.module.css'

/**
 * 迁移前的订单：从旧站迁过来的本人订单，只读。没有就整块不画（新装的站点、迁移后才注册的人）；
 * 读失败时只在这块里给重试，不影响上面的订单。展开不走地址（`#/orders/<id>` 只认新订单）。
 */
export function LegacyOrders() {
  const pages = useLegacyOrders()
  const [open, setOpen] = useState<string | null>(null)

  if (pages.isError) {
    return (
      <section className={css.legacy}>
        <SectionTitle>迁移前的订单</SectionTitle>
        <LoadError error={pages.error} onRetry={() => void pages.refetch()} what="迁移前的订单" />
      </section>
    )
  }
  const rows = pages.data?.pages.flatMap((p) => p.orders) ?? []
  const total = pages.data?.pages[0]?.total ?? 0
  if (rows.length === 0) return null

  return (
    <section className={css.legacy}>
      <SectionTitle aside={<span className={css.legacyCount}>{total} 笔</span>}>迁移前的订单</SectionTitle>
      <p className={css.legacyNote}>本站迁移之前在旧系统下的订单，只能查看。</p>
      <Rows>
        {rows.map((o) => (
          <LegacyLine key={o.id} order={o} open={o.id === open} onToggle={() => setOpen(o.id === open ? null : o.id)} />
        ))}
      </Rows>
      {pages.hasNextPage && (
        <button type="button" className={css.more} disabled={pages.isFetchingNextPage} onClick={() => void pages.fetchNextPage()}>
          {pages.isFetchingNextPage ? '正在加载…' : `显示更早的订单（还有 ${total - rows.length} 笔）`}
        </button>
      )}
    </section>
  )
}

function LegacyLine({ order, open, onToggle }: { order: LegacyOrder; open: boolean; onToggle: () => void }) {
  const badge = LEGACY_BADGE[order.status]
  const muted = badge.tone === 'neutral'
  return (
    <div className={cx(css.od, muted && css.off)}>
      <button type="button" className={css.odRow} aria-expanded={open} onClick={onToggle}>
        <IconDisc name={LEGACY_ICON[order.kind]} tone={muted ? 'muted' : 'brand'} className={css.odIco} />
        <span className={css.rt}>
          <b>{legacyTitle(order)}</b>
          <small>
            <Num className={css.mono}>{order.trade_no}</Num> · {shortDateTime(order.created_at)}
          </small>
        </span>
        <span className={css.oa}>
          <Num>{formatMoney(order.total_amount)}</Num>
          {/* 最少样式版：已支付不上色 */}
          <Tag tone="neutral">{badge.label}</Tag>
        </span>
        <Icon name="chev" size={18} className={css.chev} />
      </button>
      {open && <LegacyReceipt order={order} />}
    </div>
  )
}

function LegacyReceipt({ order }: { order: LegacyOrder }) {
  const toast = useToast()
  const paid = order.status !== 'cancelled'
  return (
    <div className={css.rc}>
      <div className={cx(css.rcRes, !paid && css.rcResOff)}>
        <i aria-hidden="true">{paid ? '✓' : '–'}</i>
        {order.status === 'cancelled'
          ? '已取消，没有付款'
          : order.paid_at
            ? `${shortDateTime(order.paid_at)} 已支付${order.status === 'offset' ? '，后来换套餐时算进了新套餐的价钱' : ''}`
            : '已支付'}
      </div>
      <div className={css.rcBox}>
        {legacyLines(order).map((l) => (
          <div key={l.k} className={cx(css.rcLn, l.total && css.rcTot)}>
            <span>{l.k}</span>
            <Num>
              {l.minus ? '−' : ''}
              {l.v}
            </Num>
          </div>
        ))}
        {paid && order.payment_name && (
          <div className={css.rcLn}>
            <span>付款方式</span>
            <span>{order.payment_name}</span>
          </div>
        )}
      </div>
      <div className={css.rcFoot}>
        <span>
          订单号 <Num className={css.mono}>{order.trade_no}</Num>
          <button
            type="button"
            className={css.copy}
            onClick={() =>
              void copyText(order.trade_no).then((ok) => toast(ok ? '订单号已复制' : '复制失败，请手动选择', ok ? undefined : 'danger'))
            }
          >
            复制
          </button>
        </span>
      </div>
    </div>
  )
}
