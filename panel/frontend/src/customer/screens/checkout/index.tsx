import { href, useHashLocation } from '../../../core/router'
import { Empty, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn } from '../../kit'
import type { CustomerScreenProps } from '../index'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { useHoldings } from '../common/holdings'
import css from './Checkout.module.css'
import { ConfirmForm } from './Confirm'
import { Done } from './Done'
import { LandingChooser } from './Landing'
import { parseTarget, type Problem as ProblemKind } from './logic'
import { NodeConfirm } from './NodeConfirm'
import { Pay } from './Pay'
import { ReportNotice } from '../../../shell/ReportNotice'

// ---------------------------------------------------------------------------
// 确认（#/checkout?…，地址见 logic.ts）、付款（#/checkout/pay/<订单>）、完成（#/checkout/done/<订单>）
// ---------------------------------------------------------------------------
export default function Checkout({ rest }: CustomerScreenProps) {
  const [step, orderId] = rest
  if (step === 'pay' && orderId) return <Pay orderId={orderId} />
  if (step === 'done' && orderId) return <Done orderId={orderId} />
  return <Confirm />
}

function Confirm() {
  const { query } = useHashLocation()
  const node = query.get('node')
  // 独立节点（?node=<商品>）不走套餐目录，自己取商品与报价
  if (node) return <NodeConfirm productId={node} requested={query.get('price')} />
  return <PlanConfirm />
}

function PlanConfirm() {
  const { query } = useHashLocation()
  const h = useHoldings()
  const plans = usePlans()
  const queries = [h.subs, plans]
  if (queries.some((q) => q.isPending)) {
    return (
      <div className={css.ck} aria-busy="true">
        <Skeleton height={320} />
        <Skeleton height={320} />
      </div>
    )
  }
  const failed = queries.find((q) => q.isError)
  if (failed) {
    return (
      <div className={css.card}>
        <LoadError error={failed.error} onRetry={() => queries.forEach((q) => void q.refetch())} what="价格" />
      </div>
    )
  }
  const parsed = parseTarget(query, h.held, plans.data!)
  if ('problem' in parsed) return <Problem kind={parsed.problem} />
  const t = parsed.target
  if (t.kind === 'choose') {
    const plan = plans.data!.find((p) => p.id === t.planId)
    if (!plan) return <Problem kind="plan_gone" />
    return <LandingChooser planId={t.planId} plan={plan} h={h} price={query.get('price')} />
  }
  // 目标变了就整块重建：选项、余额开关与幂等键都从头来
  const identity = `${t.kind}:${'subId' in t ? t.subId : ''}:${'planId' in t ? t.planId : ''}`
  return <ConfirmForm key={identity} target={t} h={h} plans={plans.data!} requested={query.get('price')} />
}

const PROBLEMS: Readonly<Record<ProblemKind, readonly [string, string]>> = {
  missing: ['还没选要买什么', '先到选购页挑一个套餐。'],
  plan_gone: ['这个套餐已经停售了', '去选购页看看别的套餐。'],
  sub_gone: ['这一份现在不能这样操作', '它可能已经停用了，或者不在你的账号下。可以另买一份。'],
}

/** 确认页地址里表示操作的参数（logic.ts 的 parseTarget 按这个次序认） */
const ACTIONS = ['reset', 'boost', 'renew', 'stack', 'change', 'new', 'plan'] as const

function Problem({ kind }: { kind: ProblemKind }) {
  usePageHead('确认', '/plans')
  const { query } = useHashLocation()
  const [title, description] = PROBLEMS[kind]
  // 代号带上是哪种操作（续费、重置……）：12-10 续费页误判只出在 renew 上，和别的操作混在一起就看不出变多
  const action = ACTIONS.find((a) => query.get(a))
  return (
    <>
      <ReportNotice kind={`checkout.${kind}${action ? `.${action}` : ''}`} />
      <Empty
        title={title}
        description={description}
        action={<Btn href={href('/plans')} tone="soft">去选购</Btn>}
      />
    </>
  )
}
