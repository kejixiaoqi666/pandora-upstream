import { useMemo, useState } from 'react'
import { href, navigate, useHashLocation } from '../../../core/router'
import { Empty, Segmented, Skeleton, type SegmentedOption } from '../../../ui'
import { pickPrimary } from '../../queries'
import { Icon } from '../../kit'
import { LoadError, Slot } from '../common/Blocks'
import { boostRow } from '../common/card-text'
import { listable, usePlans, type PeriodKey, type PlanKind } from '../common/catalog'
import { useHoldings, type Holdings } from '../common/holdings'
import { useNodeShop } from '../common/node-shop'
import { periodName } from '../common/PlanCard'
import { useSubscriptionUsage } from '../common/subscriptions'
import { defaultPeriod, periodChoices, withPeriod } from './labels'
import { NodeList } from './NodeList'
import { OnceList } from './OnceList'
import css from './Plans.module.css'
import { TimeList } from './TimeList'

// ---------------------------------------------------------------------------
// 选购：按时间 / 一次性两类套餐，另加「独立节点」（有可买的节点商品时才有）；?kind= 指定，缺省按时间（只持有一次性时缺省一次性）。
// 内容区顶上一行工具栏（12-04 展示稿）：左边页签分段、下面一行说明；右边是按时间页签的付款时长分段。
// ---------------------------------------------------------------------------

/** 页签：两类套餐，加独立节点（不是套餐的一类，单独买一个节点放进自己的一份订阅） */
type ListKind = PlanKind | 'node'

const KIND_OPTIONS: readonly SegmentedOption<ListKind>[] = [
  { value: 'subscription', label: '按时间' },
  { value: 'one_time', label: '一次性' },
  { value: 'node', label: '独立节点' },
]

/** 页签下一句话：只说这一类和别的不同在哪（12-05 减字） */
const SEG_CAPS: Readonly<Record<ListKind, string>> = {
  subscription: '流量每期重新给满',
  one_time: '流量不清零，用完为止',
  node: '单独买一个节点，放进你的一份订阅里用；每月流量单独算，按购买日清零，用完只停这个节点',
}

const isListKind = (v: string | null): v is ListKind => v === 'subscription' || v === 'one_time' || v === 'node'

function defaultKind(held: Holdings['held'], kinds: ReadonlySet<ListKind>): ListKind {
  if (kinds.size === 1) return kinds.values().next().value!
  if (held.length > 0 && held.every((s) => s.plan_kind === 'one_time') && kinds.has('one_time')) return 'one_time'
  return kinds.has('subscription') || !kinds.has('one_time') ? 'subscription' : 'one_time'
}

/** 卡片下的加油包入口（#156）：手上有能买加油包的订阅才有，去确认页给那一份加（多份时取到期最晚的那份）；一行字、不加框 */
function BoostEntry({ held }: { held: Holdings['held'] }) {
  const target = pickPrimary(held.filter((s) => boostRow(s) !== null))
  const row = target ? boostRow(target) : null
  if (!target || !row) return null
  return (
    <a className={css.boost} href={href('/checkout', { boost: target.id })}>
      <span className={css.boostIc}>
        <Icon name="plus" size={18} />
      </span>
      <span className={css.boostTx}>
        <b>流量加油包</b>
        <small>本期流量不够时加一些，只在本期有效</small>
      </span>
      <span className={css.boostP}>{row.price} ›</span>
    </a>
  )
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
  // 付款时长只在本页记着；选的那档不在当前选项里（套餐变了）时退回缺省
  const [picked, setPicked] = useState<PeriodKey | null>(null)

  const heldIds = useMemo(() => new Set(h.held.map((s) => s.plan_id)), [h.held])
  const shown = useMemo(() => (plans.data ?? []).filter((p) => listable(p, heldIds)), [plans.data, heldIds])
  const nodes = shop.data ?? []
  // 商品列表读失败不挡套餐：当作没有独立节点
  const catalogKinds = useMemo(() => new Set<ListKind>([...shown.map((p) => p.kind), ...(nodes.length > 0 ? (['node'] as const) : [])]), [shown, nodes.length])
  const periods = useMemo(() => periodChoices(shown), [shown])
  const period = picked !== null && periods.includes(picked) ? picked : defaultPeriod(periods)
  const asked = query.get('kind')
  const showTabs = catalogKinds.size > 1
  // 只有一类时忽略地址里的 kind，直接列那一类
  const kind: ListKind = showTabs && isListKind(asked) && catalogKinds.has(asked) ? asked : defaultKind(h.held, catalogKinds)

  if (h.subs.isPending || plans.isPending) return <Skeleton height={240} />
  if (h.subs.isError) return <LoadError error={h.subs.error} onRetry={() => void h.subs.refetch()} what="套餐" />
  if (plans.isError) return <LoadError error={plans.error} onRetry={() => void plans.refetch()} what="套餐" />

  const list = shown.filter((p) => p.kind === kind)
  // 按时间页签按所选时长筛：没有这一档的套餐不列
  const timed = withPeriod(list, period)
  return (
    <div>
      <Slot name="customer.plans.notice" />
      <div className={css.toolbar}>
        <div className={css.tbL}>
          {showTabs && (
            <Segmented label="套餐类型" size="md" className={css.seg} value={kind} onChange={setKind} options={KIND_OPTIONS.filter((o) => catalogKinds.has(o.value))} />
          )}
          <p className={css.segCap}>{SEG_CAPS[kind]}</p>
        </div>
        {kind === 'subscription' && period !== null && periods.length > 1 && (
          <Segmented
            label="买多久"
            size="md"
            className={css.seg}
            value={period}
            onChange={setPicked}
            options={periods.map((p) => ({ value: p, label: periodName(p) }))}
          />
        )}
      </div>
      {kind === 'node' ? (
        <NodeList items={nodes} timeZone={tz} />
      ) : (kind === 'subscription' ? timed : list).length === 0 ? (
        <Empty title="暂时没有可买的套餐" description="新套餐上架后会出现在这里。" />
      ) : kind === 'subscription' ? (
        <>
          <TimeList plans={timed} h={h} period={period} />
          <BoostEntry held={h.held} />
        </>
      ) : (
        <OnceList plans={list} h={h} />
      )}
    </div>
  )
}
