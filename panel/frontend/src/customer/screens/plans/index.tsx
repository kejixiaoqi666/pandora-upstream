import { useMemo } from 'react'
import { navigate, useHashLocation } from '../../../core/router'
import { Empty, Segmented, Skeleton, type SegmentedOption } from '../../../ui'
import { PageHeadAside } from '../../head'
import { Btn, Icon } from '../../kit'
import { LoadError, SlotNotice } from '../common/Blocks'
import { listable, usePlans, type PlanKind } from '../common/catalog'
import { useHoldings, type Holdings } from '../common/holdings'
import { useNodeShop } from '../common/node-shop'
import { useSubscriptionUsage } from '../common/subscriptions'
import { PlanCard } from '../common/PlanCard'
import { planCardView } from './labels'
import { NodeList } from './NodeList'
import { OnceList } from './OnceList'
import { PickList } from './PickList'
import css from './Plans.module.css'

// ---------------------------------------------------------------------------
// 选购：按时间 / 一次性两类套餐，另加「独立节点」（有可买的节点商品时才有）；?kind= 指定，缺省按时间（只持有一次性时缺省一次性）。
// ---------------------------------------------------------------------------

/** 页签：两类套餐，加独立节点（不是套餐的一类，单独买一个节点放进自己的一份订阅） */
type ListKind = PlanKind | 'node'

const KIND_OPTIONS: readonly SegmentedOption<ListKind>[] = [
  { value: 'subscription', label: '按时间' },
  { value: 'one_time', label: '一次性' },
  { value: 'node', label: '独立节点' },
]

const SEG_CAPS: Readonly<Record<ListKind, string>> = {
  subscription: '月 / 季 / 半年 / 年付，每期给流量，到下一期重新给满',
  one_time: '付一次，流量用完为止，不会清零',
  node: '单独买一个节点，放进你的一份订阅里用；每月流量单独算，按购买日清零，用完只停这个节点',
}

// 顶栏界面的商店顶部四张卖点卡（ez-theme 的固定文案）；classic 不显示（Plans.module.css 的 .features 只在 data-skin='topnav' 下画）
const FEATURES: readonly { icon: 'link' | 'chart' | 'desk' | 'phone'; title: string; text: string }[] = [
  { icon: 'link', title: '全球节点', text: '遍布全球的高速线路' },
  { icon: 'chart', title: '极速体验', text: '低延迟、大带宽' },
  { icon: 'desk', title: '流媒体解锁', text: '解锁各地流媒体服务' },
  { icon: 'phone', title: '多设备支持', text: '手机、电脑同时在线' },
]

const isListKind = (v: string | null): v is ListKind => v === 'subscription' || v === 'one_time' || v === 'node'

function defaultKind(held: Holdings['held'], kinds: ReadonlySet<ListKind>): ListKind {
  if (kinds.size === 1) return kinds.values().next().value!
  if (held.length > 0 && held.every((s) => s.plan_kind === 'one_time') && kinds.has('one_time')) return 'one_time'
  return kinds.has('subscription') || !kinds.has('one_time') ? 'subscription' : 'one_time'
}

export default function Plans() {
  const { query } = useHashLocation()
  const h = useHoldings()
  const plans = usePlans()
  const shop = useNodeShop()
  // 日期按切日时区显示（screens-customer.md「日期显示」），取第一份的按日用量（我的套餐已拉过，同键共用缓存）
  const tz = useSubscriptionUsage(h.held[0]?.id).data?.timezone
  // 总是写明 kind：缺省值随持有变（只持有一次性时缺省是一次性），省掉就切不回「按时间」
  const setKind = (kind: ListKind) => navigate('/plans', { query: { ...Object.fromEntries(query), kind }, replace: true })

  const heldIds = useMemo(() => new Set(h.held.map((s) => s.plan_id)), [h.held])
  const shown = useMemo(() => (plans.data ?? []).filter((p) => listable(p, heldIds)), [plans.data, heldIds])
  const nodes = shop.data ?? []
  // 商品列表读失败不挡套餐：当作没有独立节点
  const catalogKinds = useMemo(() => new Set<ListKind>([...shown.map((p) => p.kind), ...(nodes.length > 0 ? (['node'] as const) : [])]), [shown, nodes.length])
  const asked = query.get('kind')
  const showTabs = catalogKinds.size > 1
  // 只有一类时忽略地址里的 kind，直接列那一类
  const kind: ListKind = showTabs && isListKind(asked) && catalogKinds.has(asked) ? asked : defaultKind(h.held, catalogKinds)

  if (h.subs.isPending || plans.isPending) return <Skeleton height={240} />
  if (h.subs.isError) return <LoadError error={h.subs.error} onRetry={() => void h.subs.refetch()} what="套餐" />
  if (plans.isError) return <LoadError error={plans.error} onRetry={() => void plans.refetch()} what="套餐" />

  if (kind === 'node') {
    return (
      <div>
        <SlotNotice name="customer.plans.notice" />
        {showTabs && (
          <PageHeadAside>
            <Segmented label="套餐类型" size="md" value={kind} onChange={setKind} options={KIND_OPTIONS.filter((o) => catalogKinds.has(o.value))} />
          </PageHeadAside>
        )}
        <p className={css.segCap}>{SEG_CAPS.node}</p>
        <NodeList items={nodes} timeZone={tz} />
      </div>
    )
  }
  const list = shown.filter((p) => p.kind === kind)
  return (
    <div>
      <SlotNotice name="customer.plans.notice" />
      <div className={css.features} aria-hidden="true">
        {FEATURES.map((f) => (
          <div key={f.title} className={css.feature}>
            <span className={css.featureIcon}>
              <Icon name={f.icon} size={24} />
            </span>
            <span>
              <b>{f.title}</b>
              <small>{f.text}</small>
            </span>
          </div>
        ))}
      </div>
      {showTabs && (
        <PageHeadAside>
          <Segmented label="套餐类型" size="md" value={kind} onChange={setKind} options={KIND_OPTIONS.filter((o) => catalogKinds.has(o.value))} />
        </PageHeadAside>
      )}
      <p className={css.segCap}>{SEG_CAPS[kind]}</p>
      {list.length === 0 ? (
        <Empty title="暂时没有可买的套餐" description="新套餐上架后会出现在这里。" />
      ) : kind === 'subscription' ? (
        <>
          <div className={css.plans}>
            {list.map((plan) => {
              const v = planCardView(plan, h.held, h.naming)
              const badge = v.tag
                ? { text: v.tag.text, tone: v.tag.tone === 'brand' ? ('solid' as const) : ('soft' as const) }
                : null
              return (
                <PlanCard
                  key={plan.id}
                  plan={v.shown}
                  site={h.site}
                  badge={badge}
                  current={v.current}
                  factsNote={v.nextUsage}
                  action={
                    <Btn
                      href={v.href}
                      tone={v.current ? 'hot' : v.primary ? 'primary' : 'soft'}
                      id={`btn-plan-${plan.id}`}
                    >
                      {v.cta}
                    </Btn>
                  }
                  note={v.note}
                />
              )
            })}
          </div>
          <PickList plans={list} h={h} />
        </>
      ) : (
        <OnceList plans={list} h={h} />
      )}
    </div>
  )
}
