import { isApiError } from '../../../core/api-error'
import { href } from '../../../core/router'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Empty, useToast } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn, Chip } from '../../kit'
import { LoadError } from '../common/Blocks'
import { goneHelp, isExpiredNow, renewText } from '../common/card-text'
import { protocolLabel, rateLabel } from '../common/clients'
import { useHoldings } from '../common/holdings'
import { leftOf } from '../common/purchase'
import { usePlanTraffic, useSubscriptionNodes, type Subscription } from '../common/subscriptions'
import { pausedNote } from './logic'
import { useResume } from './queries'
import { UsageCard, UsageSkeleton } from './UsageCard'
import css from './Pages.module.css'
import { ReportNotice } from '../../../shell/ReportNotice'

/** 节点与每天用量（原型没画）：从卡片「节点和每天用量 ›」进来 */
export function Detail({ id }: { id: string }) {
  usePageHead('节点和每天用量', '/subs')
  const h = useHoldings()
  if (h.subs.isPending)
    return (
      <div className={css.grid}>
        <UsageSkeleton />
        <NodesSkeleton />
      </div>
    )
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
        <Usage sub={sub} />
        <NodesCard sub={sub} />
      </div>
    </div>
  )
}

function Usage({ sub }: { sub: Subscription }) {
  const { summary, resetAt } = usePlanTraffic(sub)
  const expiresAt = sub.plan_kind === 'one_time' && !sub.permanent ? sub.current_period_end : null
  // 已到期、本期流量用完（与主卡同一口径）时不预测「够不够用」
  const stop = isExpiredNow(sub) ? 'expired' : leftOf(sub).left === 0 ? 'used_up' : null
  return <UsageCard subscriptionId={sub.id} summary={summary} resetAt={resetAt} expiresAt={expiresAt} resetPrice={sub.reset_price} stop={stop} />
}

/**
 * 接口回 404（这一份不在生效中，或链接停了）时说为什么、给恢复的去处，和主卡同一个按钮：
 * 已到期按卡上真有的恢复办法（续费 → 叠加 → 换个套餐 → 另买一份）；链接长期没用暂停的就地「恢复使用」，别人停的说找谁
 */
function Unavailable({ sub }: { sub: Subscription }) {
  const toast = useToast()
  const resume = useResume()
  if (isExpiredNow(sub)) {
    const to = renewText(sub)
      ? { label: '续费', href: href('/checkout', { renew: sub.id }) }
      : sub.plan_kind === 'one_time' && sub.stackable
        ? { label: '再买同款，叠加上去', href: href('/checkout', { stack: sub.id }) }
        : sub.changeable
          ? { label: '换个套餐', href: href(`/subs/${sub.id}/change`) }
          : { label: '另买一份', href: href('/subs/new') }
    return (
      <Empty
        bare
        title="现在没有可用节点"
        description={`这一份已经到期了，${goneHelp(sub).note.replace(/^节点已经停了。/, '')}`}
        action={<Btn href={to.href}>{to.label}</Btn>}
      />
    )
  }
  const paused = pausedNote(sub)
  if (paused) {
    return (
      <Empty
        bare
        title="现在没有可用节点"
        description={`${paused.title}。${paused.text}`}
        action={
          paused.selfResume ? (
            <Btn
              busy={resume.isPending}
              onClick={() =>
                resume.mutate(sub.id, {
                  onSuccess: () => toast('已恢复，在 App 里更新一次订阅就能用'),
                  onError: () => toast('恢复失败，请稍后再试', 'danger'),
                })
              }
            >
              恢复使用
            </Btn>
          ) : undefined
        }
      />
    )
  }
  return (
    <Empty
      bare
      title="现在没有可用节点"
      description="这一份的链接暂时用不了，请到工单支持告诉我们。"
      action={
        <Btn tone="soft" href={href('/tickets')}>
          去工单支持
        </Btn>
      }
    />
  )
}

// 保留规则 3：只有名称 / 协议 / 倍率；这一份不在可用状态时接口回 404
function NodesCard({ sub }: { sub: Subscription }) {
  const nodes = useSubscriptionNodes(sub.id)
  if (nodes.isPending) return <NodesSkeleton />
  const unavailable = nodes.isError && isApiError(nodes.error, 'not_found')
  return (
    <section className={css.card}>
      <div className={css.cardHead}>
        <h2>可用节点</h2>
        {nodes.data && <span>{nodes.data.count} 个</span>}
      </div>
      {unavailable ? (
        <Unavailable sub={sub} />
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
                {rate && <Chip tone={n.traffic_rate > 1 ? 'solid' : 'soft'}>{rate}</Chip>}
                <span className={css.nodeProto}>{protocolLabel(n.protocol)}</span>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

function NodesSkeleton() {
  return (
    <SkeletonOf label="节点加载中">
      <div className={css.card}>
        <div className={css.cardHead}>
          <h2>可用节点</h2>
          <span>0 个</span>
        </div>
        <ul className={css.nodes}>
          {[0, 1, 2, 3, 4].map((i) => (
            <li key={i} className={css.node}>
              <span className={css.nodeName}>节点名称 0{i}</span>
              <span className={css.nodeProto}>VLESS</span>
            </li>
          ))}
        </ul>
      </div>
    </SkeletonOf>
  )
}
