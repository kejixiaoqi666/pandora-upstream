import { isApiError } from '../../../core/api-error'
import { href } from '../../../core/router'
import { Empty, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn, Chip } from '../../kit'
import { LoadError } from '../common/Blocks'
import { protocolLabel, rateLabel } from '../common/clients'
import { useHoldings } from '../common/holdings'
import { usePlanTraffic, useSubscriptionNodes, type Subscription } from '../common/subscriptions'
import { UsageCard } from './UsageCard'
import css from './Pages.module.css'
import { ReportNotice } from '../../../shell/ReportNotice'

/** 节点与每天用量（原型没画）：从卡片「节点和每天用量 ›」进来 */
export function Detail({ id }: { id: string }) {
  usePageHead('节点和每天用量', '/subs')
  const h = useHoldings()
  if (h.subs.isPending) return <Skeleton height={200} />
  if (h.subs.isError) return <LoadError error={h.subs.error} onRetry={() => void h.subs.refetch()} what="套餐" />
  const sub = h.held.find((s) => s.id === id)
  if (!sub)
    return (
      <>
        <ReportNotice kind="subs.not_found" />
        <Empty
          title="找不到这一份"
          description="可能已经停用了。"
          action={
            <Btn href={href('/subs')} tone="soft">
              回到我的套餐
            </Btn>
          }
        />
      </>
    )
  return (
    <div className={css.page}>
      {h.naming.multi && <p className={css.lead}>{h.naming.dn(sub)}</p>}
      <div className={css.grid}>
        <NodesCard subscriptionId={sub.id} />
        <Usage sub={sub} />
      </div>
    </div>
  )
}

function Usage({ sub }: { sub: Subscription }) {
  const { summary, resetAt } = usePlanTraffic(sub)
  const expiresAt = sub.plan_kind === 'one_time' && !sub.permanent ? sub.current_period_end : null
  return <UsageCard subscriptionId={sub.id} summary={summary} resetAt={resetAt} expiresAt={expiresAt} resetPrice={sub.reset_price} />
}

// 保留规则 3：只有名称 / 协议 / 倍率；这一份不在可用状态时接口回 404
function NodesCard({ subscriptionId }: { subscriptionId: string }) {
  const nodes = useSubscriptionNodes(subscriptionId)
  const unavailable = nodes.isError && isApiError(nodes.error, 'not_found')
  return (
    <section className={css.card}>
      <div className={css.cardHead}>
        <h2>可用节点</h2>
        {nodes.data && <span>{nodes.data.count} 个 · App 里可以测速</span>}
      </div>
      {nodes.isPending ? (
        <div className={css.nodeLoad}>
          <Skeleton height={16} />
          <Skeleton height={16} />
          <Skeleton width="60%" height={16} />
        </div>
      ) : unavailable ? (
        <Empty bare title="现在没有可用节点" description="这一份待续费或已暂停时节点不会下发，续费后自动恢复。" />
      ) : nodes.isError ? (
        <LoadError error={nodes.error} onRetry={() => void nodes.refetch()} what="节点" />
      ) : nodes.data.nodes.length === 0 ? (
        <Empty bare title="这个套餐暂时没有节点" description="节点上线后会自动出现，在 App 里更新一次就能看到。" />
      ) : (
        <ul className={css.nodes}>
          {nodes.data.nodes.map((n, i) => {
            const rate = rateLabel(n.traffic_rate)
            return (
              <li key={`${n.name}-${i}`} className={css.node}>
                <span className={css.nodeName}>{n.name}</span>
                <span className={css.nodeProto}>{protocolLabel(n.protocol)}</span>
                {/* 倍率 > 1 深绿实心提醒，1 倍的用白底 */}
                {rate && <Chip tone={n.traffic_rate > 1 ? 'solid' : 'soft'}>{rate}</Chip>}
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
