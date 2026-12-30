import { useEffect, useState } from 'react'
import { href, useHashLocation } from '../../../core/router'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Empty } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn } from '../../kit'
import { useBalance, useSiteTimeZone } from '../../queries'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { useHoldings } from '../common/holdings'
import { AddToApp } from '../common/ImportSheet'
import { archivedRefundText, isPlanArchivedRefund, PAID_STATUSES, useOrder } from '../common/orders'
import { ResultView, subsPath, type ResultInfo } from '../common/Result'
import { UpdateHelpLink } from '../common/UpdateHelp'
import { doneLines, doneSub, readDone } from './result-copy'
import { PAGE_CARD } from './Parts'
import { ReportNotice } from '../../../shell/ReportNotice'

const POLL_MS = 3000
const POLL_LIMIT_MS = 120_000

/** 加载占位用的样例，只取它的轮廓 */
const SAMPLE: ResultInfo = { title: '续费好了', happened: ['你的套餐用到 1月31日（原来 1月1日）', '支付宝付了 ¥00.00'], kept: ['链接没变，不用重新添加'] }

/**
 * 完成（原型 result）：#/checkout/done/<订单>?k=…。收银台回跳时订单可能还没入账，3 秒查一次、最多 2 分钟。
 * 新买一份直接在这一页添加到 App；换套餐、买节点写「点一次更新」；其余只有结果和「回到我的套餐」。
 */
export function Done({ orderId }: { orderId: string }) {
  const { query } = useHashLocation()
  const [timedOut, setTimedOut] = useState(false)
  const order = useOrder(orderId, timedOut ? false : POLL_MS)
  const h = useHoldings()
  const plans = usePlans()
  const balance = useBalance()
  const timeZone = useSiteTimeZone()
  const ctx = readDone(query)
  const paid = order.data !== undefined && PAID_STATUSES.has(order.data.status)
  // 回我的套餐时选中这一单办的那一份（不在手上的就照常落到第一份）
  const sub = paid ? doneSub(order.data!, ctx, h.held) : undefined
  usePageHead('完成', subsPath(sub?.id))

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
      <SkeletonOf label="付款结果加载中">
        <ResultView info={SAMPLE} />
      </SkeletonOf>
    )
  }
  if (order.isError) return <LoadError error={order.error} onRetry={() => void order.refetch()} what="订单" />
  const o = order.data!
  if (!paid && isPlanArchivedRefund(o)) {
    // 套餐归档后才付款（10-16）：不开通，钱已转进钱包余额
    return (
      <div className={PAGE_CARD}>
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
      <div className={PAGE_CARD}>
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
  const plan = plans.data?.find((p) => p.id === sub?.plan_id)
  const lines = doneLines(ctx, o, sub, plan, h.held, h.naming, balance.data?.balance ?? null, timeZone)
  const next =
    lines.showNewLink && sub ? (
      <AddToApp sub={sub} url={h.urlOf(sub.id)} naming={h.naming} title="添加到 App 就能用了" />
    ) : lines.updateHint ? (
      <>
        <p className="text-body">{lines.updateHint}</p>
        <UpdateHelpLink />
      </>
    ) : undefined
  return <ResultView info={{ title: lines.title, next, happened: lines.happened, kept: lines.kept, changeable: lines.changeable, subId: sub?.id }} />
}
