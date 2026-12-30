import { useState, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { copyText } from '../../../core/clipboard'
import { href } from '../../../core/router'
import { Skeleton, useToast } from '../../../ui'
import { useSiteTimeZone } from '../../queries'
import { LoadError } from '../common/Blocks'
import type { QueryOutcome } from '../common/order-query'
import { orderReceipt, useOrder, type ReceiptLine } from '../common/orders'
import { PaymentRefresh, RefreshNote } from './Pending'
import { TEXT_BTN } from './Parts'

/** 左缘对齐订单标题：行内边距 16 + 图标 36 + 间距 12（手机上不画图标）；右缘对齐行上的金额：间距 12 + 箭头 18 + 行内边距 16 */
const BOX = 'pt-1 pr-11.5 pb-4 pl-4 sm:pl-16'
/** 明细里的金额：等宽数字，小数点上下对齐；字重跟着行走，只有合计那行加重 */
const AMOUNT = 'flex-none text-foreground tabular-nums'

/** 展开的收据：结果一句、金额行、怎么付的、订单号；新订单与迁移前的订单共用 */
export function ReceiptView({
  ok,
  result,
  lines,
  payments,
  orderNo,
  children,
  foot,
}: {
  ok: boolean
  result: string
  lines: readonly ReceiptLine[]
  payments: ReadonlyArray<{ name: string; meta?: string; amount?: string }>
  orderNo: string
  children?: ReactNode
  foot?: ReactNode
}) {
  const toast = useToast()
  const copy = () => void copyText(orderNo).then((done) => toast(done ? '订单号已复制' : '复制失败，请手动选择', done ? undefined : 'danger'))
  return (
    <div className={BOX}>
      <div className={cn('text-label font-medium', ok ? 'text-success' : 'text-muted-foreground')}>{result}</div>
      <div className="mt-2 space-y-2 text-label text-muted-foreground">
        {lines.map((l) => (
          <div key={l.k} className={cn('flex justify-between gap-3', l.total && 'border-t border-border pt-2 font-semibold text-foreground')}>
            <span>
              {l.k}
              {l.code && <span className="ml-1">{l.code}</span>}
            </span>
            <span className={AMOUNT}>
              {l.minus ? '−' : l.plus ? '+' : ''}
              {l.v}
            </span>
          </div>
        ))}
        {payments.map((p, i) => (
          <div key={i} className="flex justify-between gap-3">
            <span>
              {p.name}
              {p.meta && <span className="ml-2 tabular-nums">{p.meta}</span>}
            </span>
            {p.amount && <span className={AMOUNT}>{p.amount}</span>}
          </div>
        ))}
      </div>
      {children}
      <div className="mt-1 flex flex-wrap items-center gap-x-2 text-label text-muted-foreground">
        <span className="py-1 wrap-anywhere">
          订单号 <span className="font-mono">{orderNo}</span>
        </span>
        <button type="button" aria-label="复制订单号" className={cn(TEXT_BTN, 'text-brand hover:text-brand')} onClick={copy}>
          复制
        </button>
        {foot && <span className="ml-auto">{foot}</span>}
      </div>
    </div>
  )
}

export function Receipt({ id }: { id: string }) {
  const tz = useSiteTimeZone()
  const detail = useOrder(id)
  const [outcome, setOutcome] = useState<QueryOutcome>()

  if (detail.isPending) {
    return (
      <div className={BOX}>
        <Skeleton height={120} />
      </div>
    )
  }
  if (detail.isError) {
    return (
      <div className={BOX}>
        <LoadError error={detail.error} onRetry={() => void detail.refetch()} what="订单明细" />
      </div>
    )
  }

  const r = orderReceipt(detail.data, tz)
  const refresh = detail.data.status === 'pending_payment' && detail.data.has_payment_intent
  return (
    <ReceiptView
      ok={r.result.ok}
      result={r.result.text}
      lines={r.lines}
      // 只付了一笔时金额就是上面的「实付」，不重复写
      payments={r.payments.map((p) => ({ name: p.name, meta: p.meta, ...(r.payments.length > 1 ? { amount: p.amount } : {}) }))}
      orderNo={detail.data.order_no}
      foot={
        <a href={href('/tickets/new', { order: id })} className={cn(TEXT_BTN, 'text-brand hover:text-brand')}>
          有疑问？提交工单
        </a>
      }
    >
      {refresh && <PaymentRefresh orderId={id} onOutcome={setOutcome} />}
      <RefreshNote outcome={outcome} />
    </ReceiptView>
  )
}
