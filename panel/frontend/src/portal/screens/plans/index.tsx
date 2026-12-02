import { useMemo } from 'react'
import { navigate, useHashLocation } from '../../../core/router'
import { Empty, Segmented, Skeleton, type SegmentedOption } from '../../../ui'
import { PageHeadAside } from '../../head'
import { Btn, Icon } from '../../kit'
import { LoadError, SlotNotice } from '../common/Blocks'
import { listable, usePlans, type PlanKind } from '../common/catalog'
import { useHoldings, type Holdings } from '../common/holdings'
import { useNodeShop } from '../common/nodeShop'
import { PlanCard } from '../common/PlanCard'
import { planCardView } from './labels'
import { NodeList } from './NodeList'
import { OnceList } from './OnceList'
import { PickList } from './PickList'
import css from './Plans.module.css'

// ---------------------------------------------------------------------------
// 选购：按时间 / 一次性两类套餐；?kind= 指定，缺省按时间（只持有一次性时缺省一次性）。
// ---------------------------------------------------------------------------

const KIND_OPTIONS: readonly SegmentedOption<PlanKind>[] = [
  { value: 'subscription', label: '按时间' },
  { value: 'one_time', label: '一次性' },
]

const SEG_CAPS: Readonly<Record<PlanKind | 'node', string>> = {
  node: '单独买一个节点，放进你的一份套餐里用，按节点自己的每月流量算、不占套餐流量，到期自动消失；有一份正在用的套餐就能买',
  subscription: '月 / 季 / 半年 / 年付，每期给流量，到下一期重新给满',
  one_time: '付一次，流量用完为止，不会清零',
}

// 胶囊界面的商店顶部四张卖点卡（ez-theme 的固定文案）；classic 不显示（Plans.module.css 的 .features 只在 data-skin='capsule' 下画）
const FEATURES: readonly { icon: 'link' | 'chart' | 'desk' | 'phone'; title: string; text: string }[] = [
  { icon: 'link', title: '全球节点', text: '遍布全球的高速线路' },
  { icon: 'chart', title: '极速体验', text: '低延迟、大带宽' },
  { icon: 'desk', title: '流媒体解锁', text: '解锁各地流媒体服务' },
  { icon: 'phone', title: '多设备支持', text: '手机、电脑同时在线' },
]

function defaultKind(held: Holdings['held'], kinds: ReadonlySet<PlanKind>): PlanKind {
  if (kinds.size === 1) return kinds.values().next().value!
  if (held.length > 0 && held.every((s) => s.plan_kind === 'one_time')) return 'one_time'
  return 'subscription'
}

export default function Plans() {
  const { query } = useHashLocation()
  const h = useHoldings()
  const plans = usePlans()
  const nodeShop = useNodeShop()
  // 总是写明 kind：缺省值随持有变（只持有一次性时缺省是一次性），省掉就切不回「按时间」
  const setKind = (kind: PlanKind | 'node') => navigate('/plans', { query: { ...Object.fromEntries(query), kind }, replace: true })

  const heldIds = useMemo(() => new Set(h.held.map((s) => s.plan_id)), [h.held])
  const shown = useMemo(() => (plans.data ?? []).filter((p) => listable(p, heldIds)), [plans.data, heldIds])
  const catalogKinds = useMemo(() => new Set(shown.map((p) => p.kind)), [shown])
  const asked = query.get('kind')
  const nodeItems = nodeShop.data ?? []
  const showNode = nodeItems.length > 0
  // 只有一类时忽略地址里的 kind，直接列那一类
  const askedNode = showNode && asked === 'node'
  const segOptions: readonly SegmentedOption<PlanKind | 'node'>[] = [...KIND_OPTIONS.filter((o) => catalogKinds.has(o.value)), ...(showNode ? [{ value: 'node' as const, label: '独立节点' }] : [])]
  const showTabs = segOptions.length > 1
  const kind: PlanKind = showTabs && (asked === 'one_time' || asked === 'subscription') && catalogKinds.has(asked) ? asked : defaultKind(h.held, catalogKinds)

  if (h.subs.isPending || plans.isPending) return <Skeleton height={240} />
  if (h.subs.isError) return <LoadError error={h.subs.error} onRetry={() => void h.subs.refetch()} what="套餐" />
  if (plans.isError) return <LoadError error={plans.error} onRetry={() => void plans.refetch()} what="套餐" />

  const list = shown.filter((p) => p.kind === kind)
  return (
    <div>
      <SlotNotice name="portal.plans.notice" />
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
          <Segmented label="套餐类型" size="md" value={askedNode ? 'node' : kind} onChange={setKind} options={segOptions} />
        </PageHeadAside>
      )}
      <p className={css.segCap}>{SEG_CAPS[askedNode ? 'node' : kind]}</p>
      {askedNode ? (
        <NodeList items={nodeItems} h={h} />
      ) : list.length === 0 ? (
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
