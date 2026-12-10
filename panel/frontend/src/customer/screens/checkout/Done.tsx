import { useEffect, useState } from 'react'
import { href, useHashLocation } from '../../../core/router'
import { Empty, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn } from '../../kit'
import { useBalance } from '../../queries'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { flowCss } from '../common/Flow'
import { useHoldings } from '../common/holdings'
import { ImportSheet, type ImportTarget } from '../common/ImportSheet'
import { LinkBox } from '../common/LinkBox'
import { archivedRefundText, isPlanArchivedRefund, PAID_STATUSES, useOrder } from '../common/orders'
import { ResultView } from '../common/Result'
import { UpdateHelpLink } from '../common/UpdateHelp'
import { doneLines, doneSub, readDone } from './result-copy'
import css from './Pay.module.css'
import { ReportNotice } from '../../../shell/ReportNotice'

const POLL_MS = 3000
const POLL_LIMIT_MS = 120_000

/**
 * 完成（原型 result）：#/checkout/done/<订单>?k=…。收银台回跳时订单可能还没入账，3 秒查一次、最多 2 分钟。
 * 「发生了什么 / 你要做的 / 没变的」；新买一份把新链接与「添加到 App」放在最上面。
 */
export function Done({ orderId }: { orderId: string }) {
  usePageHead('完成', '/subs')
  const { query } = useHashLocation()
  const [timedOut, setTimedOut] = useState(false)
  const order = useOrder(orderId, timedOut ? false : POLL_MS)
  const h = useHoldings()
  const plans = usePlans()
  const balance = useBalance()
  const [importing, setImporting] = useState<ImportTarget | null>(null)
  const ctx = readDone(query)
  const paid = order.data !== undefined && PAID_STATUSES.has(order.data.status)

  useEffect(() => {
    const timer = setTimeout(() => setTimedOut(true), POLL_LIMIT_MS)
    return () => clearTimeout(timer)
  }, [])

  // 订单已落到某一份，而订阅列表或链接列表还是这次拉到订单之前的（下单前的缓存，或付款后失效时还没履约）：
  // 先按订单重拉一次再写，不先用旧列表渲染出「W9 标准，用到 旧日期」再跳成新的。重拉过（列表比订单新）
  // 仍找不到就照常用订单上的信息写，不会一直转圈
  const landed = paid ? order.data!.subscription_id : null
  const orderAt = order.dataUpdatedAt
  const subsStale = landed !== null && !h.held.some((s) => s.id === landed) && h.subs.dataUpdatedAt < orderAt
  const linksStale = landed !== null && h.linkOf(landed) === undefined && h.links.dataUpdatedAt < orderAt
  const { subs, links } = h
  useEffect(() => {
    if (subsStale && !subs.isFetching) void subs.refetch()
    if (linksStale && !links.isFetching) void links.refetch()
  }, [subsStale, linksStale, subs, links])

  if (order.isPending || h.subs.isPending || subsStale || linksStale) {
    return (
      <div className={css.card}>
        <Skeleton height={260} />
      </div>
    )
  }
  if (order.isError) return <LoadError error={order.error} onRetry={() => void order.refetch()} what="订单" />
  const o = order.data!
  if (!paid && isPlanArchivedRefund(o)) {
    // 套餐归档后才付款（10-16）：不开通，钱已转进钱包余额
    return (
      <div className={css.card}>
        <ReportNotice kind="done.plan_retired" />
        <Empty
          bare
          title="套餐已停售，没有开通"
          description={`${archivedRefundText(o.surcharge_kept)}，可以用来买别的套餐。`}
          action={
            <Btn href={href('/wallet')} tone="soft">
              去钱包看看
            </Btn>
          }
        />
      </div>
    )
  }
  if (!paid) {
    const closed = o.status === 'cancelled' || o.status === 'expired'
    return (
      <div className={css.card}>
        {(closed || timedOut) && <ReportNotice kind={closed ? 'done.not_paid' : 'done.no_result'} />}
        <Empty
          bare
          title={closed ? '这单没有付成' : timedOut ? '还没收到付款结果' : '正在确认付款结果…'}
          description={closed ? '订单已经取消了，没有扣钱。' : timedOut ? '如果已经付了，过一会儿在订单里看看；30 分钟内没付会自动取消，不会扣钱。' : '付完一般几秒就到，这一页会自己更新。'}
          action={
            <Btn href={href(closed ? '/subs' : `/orders/${orderId}`)} tone="soft">
              {closed ? '回到我的套餐' : '去订单里看看'}
            </Btn>
          }
        />
      </div>
    )
  }
  const sub = doneSub(o, ctx, h.held)
  const plan = plans.data?.find((p) => p.id === sub?.plan_id)
  const lines = doneLines(ctx, o, sub, plan, h.held, h.naming, balance.data?.balance ?? null)
  const next =
    lines.showNewLink && sub ? (
      <>
        <p className={flowCss.lead}>在要用它的设备上把新链接添加到 App：</p>
        <LinkBox
          sub={sub}
          url={h.urlOf(sub.id)}
          naming={h.naming}
          label="新链接"
          onImport={() => {
            const url = h.urlOf(sub.id)
            if (url) setImporting({ sub, url })
          }}
        />
      </>
    ) : lines.updateHint ? (
      <>
        <p className={flowCss.lead}>{lines.updateHint}</p>
        <UpdateHelpLink />
      </>
    ) : undefined
  return (
    <>
      <ResultView info={{ title: lines.title, next, happened: lines.happened, kept: lines.kept, changeable: lines.changeable }} />
      <ImportSheet target={importing} naming={h.naming} onClose={() => setImporting(null)} />
    </>
  )
}
