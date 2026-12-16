import { useEffect, useState } from 'react'
import { href, navigate } from '../../../core/router'
import { isApiError } from '../../../core/api-error'
import { IconChevronDown, Select, Skeleton } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn } from '../../kit'
import { LoadError } from '../common/Blocks'
import type { Plan } from '../common/catalog'
import { ChoiceList } from '../common/Flow'
import type { Holdings } from '../common/holdings'
import { useLandings, type Landing } from './landings'
import { isLive, type Subscription } from '../common/subscriptions'
import { compactBytes, pickTrafficQuota, trafficSummary } from '../common/traffic'
import css from './Checkout.module.css'
import { landingChoice, landingHref } from './logic'

/** 买这个套餐前选「放到哪里」：不预选；只有一个可选项且没有置灰项时自动跳转；新开一份到了每人份数上限时置灰写原因 */
export function LandingChooser({ planId, plan, h, price }: { planId: string; plan: Plan; h: Holdings; price: string | null }) {
  const landings = useLandings(planId)
  usePageHead(`买${plan.name}`, '/plans')

  if (landings.isPending) {
    return (
      <div className={css.land} aria-busy="true">
        <Skeleton width={220} height={18} />
        <Skeleton height={160} />
      </div>
    )
  }

  if (landings.isError) {
    const err = landings.error
    const business = isApiError(err) && err.status === 409
    if (business) {
      return (
        <div className={css.card}>
          <p>{err.message}</p>
          <Btn href={href('/plans')} tone="soft">去选购</Btn>
        </div>
      )
    }
    return (
      <div className={css.card}>
        <LoadError error={err} onRetry={() => void landings.refetch()} what="可选项" />
      </div>
    )
  }

  const options = (landings.data ?? []).filter((l) => l.mode === 'new' || h.held.some((s) => s.id === l.subscription_id))
  const choice = landingChoice(options)

  if (choice.auto) {
    return <AutoLanding option={choice.auto} planId={planId} price={price} />
  }

  return <PurchaseChoices key={planId} options={options} plan={plan} h={h} go={(l) => goToCheckout(planId, l, price, false)} />
}

function PurchaseChoices({ options, plan, h, go }: { options: Landing[]; plan: Plan; h: Holdings; go: (l: Landing) => void }) {
  const [selected, setSelected] = useState<string | null>(null)
  const [source, setSource] = useState('')
  const { usable } = landingChoice(options)
  const changes = usable.filter((l) => l.mode === 'change')
  const changing = selected === 'change' && changes.length > 0
  // 只在用户点替换时带入唯一的一份。刷新后旧选择失效，不能悄悄改换另一份。
  const target = changing ? changes.find((l) => l.subscription_id === source) : usable.find((l) => optionKey(l) === selected)
  const items = options.filter((l) => l.mode !== 'change' || l.disabled_reason).map((l) => ({
    key: optionKey(l), label: optionLabel(l, plan, h), desc: l.disabled_reason ?? optionDesc(l, plan, h), disabled: !!l.disabled_reason,
  }))
  const subs = h.held.filter((s) => changes.some((l) => l.subscription_id === s.id))
    .sort((a, b) => Number(isLive(b)) - Number(isLive(a)))

  return (
    <div className={css.land} data-screen="checkout-landing">
      <p className={css.landQ}>{usable.length === 0 ? `${plan.name}现在不能再开一份` : '你想如何购买？'}</p>
      <ChoiceList
        label="购买方式"
        selected={selected}
        onSelect={(key) => {
          if (key === 'change' && changes.length === 1) setSource(changes[0]!.subscription_id!)
          setSelected(key === 'change' && changing ? null : key)
        }}
        items={changes.length === 0 ? items : [...items, {
          key: 'change',
          label: <>替换现有套餐<IconChevronDown size={16} className={css.chevron} /></>,
          desc: changing && target ? optionDesc(target, plan, h) : '沿用原来的订阅链接，其他套餐不变。',
          detail: changing && (
            <div className={css.picker}>
              {subs.length === 1 && target ? <Source sub={subs[0]!} h={h} /> : (
                <Select
                  aria-label="选择要替换的套餐"
                  placeholder="选择要替换的套餐"
                  className={css.sourceControl}
                  value={target?.subscription_id ?? ''}
                  onChange={(e) => setSource(e.target.value)}
                  options={subs.map((s) => ({ value: s.id, label: h.naming.dn(s), content: <Source sub={s} h={h} /> }))}
                />
              )}
              <div className={css.destination}><span>↓ 换成</span><b>{plan.name}</b></div>
            </div>
          ),
        }]}
      />
      <div className={css.landAct}>
        {usable.length === 0 ? <Btn href={href('/subs')} tone="soft">去我的套餐</Btn> : (
          <Btn full disabled={!target} onClick={() => target && go(target)}>下一步，核对订单</Btn>
        )}
      </div>
    </div>
  )
}

function Source({ sub, h }: { sub: Subscription; h: Holdings }) {
  const tail = h.naming.tail(sub)
  const desc = sub.label ? sub.plan_name : tail && `链接尾号 ${tail}`
  const remaining = trafficSummary(pickTrafficQuota(sub.quotas))?.remaining
  const state = !isLive(sub) ? '已过期' : remaining === null ? '流量不限' : remaining !== undefined ? `剩余 ${compactBytes(remaining)}` : ''
  return (
    <span className={css.source}>
      <span><b>{sub.label || sub.plan_name}</b>{desc && <small>{desc}</small>}</span>
      <small>{state}</small>
    </span>
  )
}

function optionKey(l: Landing): string {
  return l.mode === 'new' ? 'new' : `${l.mode}:${l.subscription_id}`
}

function optionLabel(l: Landing, plan: Plan, h: Holdings): string {
  const s = l.subscription_id ? h.held.find((x) => x.id === l.subscription_id) : undefined
  switch (l.mode) {
    case 'new':
      return '另开一份'
    case 'renew':
      return s ? `续在${h.naming.who(s)}上` : '续在原来的那份上'
    case 'stack':
      return s ? `叠加到${h.naming.who(s)}` : '叠加到原来的那份'
    case 'change':
      return s ? `把${h.naming.who(s)}换成${plan.name}` : `换成${plan.name}`
  }
}

function optionDesc(l: Landing, plan: Plan, h: Holdings): string {
  const s = l.subscription_id ? h.held.find((x) => x.id === l.subscription_id) : undefined
  const expired = s !== undefined && !isLive(s)
  switch (l.mode) {
    case 'new':
      return '获得新链接，现有套餐不受影响。'
    case 'renew':
      return expired ? '已过期，续上马上恢复 · 链接不变' : '链接不变，到期日往后延'
    case 'stack': {
      const once = plan.kind === 'one_time'
      const days = plan.prices[0]?.validity_days ?? null
      if (once && (s?.permanent || days === null)) return '总流量加上 · 链接不变'
      return '总流量加上，天数顺延 · 链接不变'
    }
    case 'change':
      return expired ? '已过期，替换后立即恢复，链接不变。' : '链接不变，原套餐没用完的部分按比例抵钱。'
  }
}

function goToCheckout(planId: string, l: Landing, price: string | null, replace: boolean) {
  const full = landingHref(planId, l, price)
  const hash = full.startsWith('#') ? full.slice(1) : full
  const [path, search] = hash.split('?')
  const query = search ? Object.fromEntries(new URLSearchParams(search)) : undefined
  navigate(path ?? '', { query, replace })
}

function AutoLanding({ option, planId, price }: { option: Landing; planId: string; price: string | null }) {
  useEffect(() => {
    goToCheckout(planId, option, price, true)
  }, [option, planId, price])
  return (
    <div className={css.land} aria-busy="true">
      <Skeleton height={200} />
    </div>
  )
}
