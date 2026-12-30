import { useEffect, useState, type ReactNode } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { href, navigate } from '../../../core/router'
import { isApiError } from '../../../core/api-error'
import { Empty, Reveal } from '../../../ui'
import { usePageHead } from '../../head'
import { Btn, Icon } from '../../kit'
import { LoadError } from '../common/Blocks'
import type { Plan } from '../common/catalog'
import type { Holdings } from '../common/holdings'
import { useLandings, type Landing } from './landings'
import { isLive, type Subscription } from '../common/subscriptions'
import { compactBytes, pickTrafficQuota, trafficSummary } from '../common/traffic'
import { landingChoice, landingHref } from './logic'

/** 买这个套餐前选「放到哪里」：点一项就进确认页，不预选；只有一个可选项且没有置灰项时自动跳转；新开一份到了每人份数上限时置灰写原因 */
export function LandingChooser({ planId, plan, h, price }: { planId: string; plan: Plan; h: Holdings; price: string | null }) {
  const landings = useLandings(planId)
  usePageHead(`买${plan.name}`, '/plans')

  if (landings.isPending) return <LandingSkeleton />
  if (landings.isError) {
    const err = landings.error
    if (isApiError(err) && err.status === 409) {
      return <Empty bare title="现在不能买这个套餐" description={err.message} action={<Btn href={href('/plans')} tone="soft">去选购</Btn>} />
    }
    return <LoadError error={err} onRetry={() => void landings.refetch()} what="可选项" />
  }

  const options = (landings.data ?? []).filter((l) => l.mode === 'new' || h.held.some((s) => s.id === l.subscription_id))
  const choice = landingChoice(options)
  if (choice.auto) return <AutoLanding option={choice.auto} planId={planId} price={price} />
  return <PurchaseChoices options={options} plan={plan} h={h} to={(l) => landingHref(planId, l, price)} />
}

const LIST = 'max-w-[560px] divide-y divide-border overflow-hidden rounded-2xl border border-border bg-card'
const ROW = 'flex w-full items-center gap-4 px-5 py-4 text-left outline-none'
const ROW_ON = 'cursor-pointer transition-colors hover:bg-sunken focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:ring-inset'

function RowText({ label, desc }: { label: ReactNode; desc: ReactNode }) {
  return (
    <span className="min-w-0 flex-1 wrap-anywhere">
      <span className="block text-body font-semibold text-foreground">{label}</span>
      {desc && <span className="mt-0.5 block text-label text-muted-foreground">{desc}</span>}
    </span>
  )
}

function PurchaseChoices({ options, plan, h, to }: { options: Landing[]; plan: Plan; h: Holdings; to: (l: Landing) => string }) {
  const [expanded, setExpanded] = useState(false)
  const { usable } = landingChoice(options)
  const changes = usable.filter((l) => l.mode === 'change')
  // 能换的不止一份时收成一行，点开再选换哪一份；只有一份就和别的选项一样直接进确认页
  const folded = changes.length > 1
  const rows = folded ? options.filter((l) => !changes.includes(l)) : options
  const subs = h.held.filter((s) => changes.some((l) => l.subscription_id === s.id)).sort((a, b) => Number(isLive(b)) - Number(isLive(a)))

  return (
    <div data-screen="checkout-landing">
      <h2 className="mb-3 text-body font-semibold">{usable.length === 0 ? `${plan.name}现在不能再开一份` : '你想如何购买？'}</h2>
      <ul role="list" aria-label="购买方式" className={LIST}>
        {rows.map((l) => (
          <li key={`${l.mode}:${l.subscription_id ?? ''}`}>
            {l.disabled_reason ? (
              <div className={cn(ROW, 'opacity-55')} aria-disabled="true">
                <RowText label={optionLabel(l, plan, h)} desc={l.disabled_reason} />
              </div>
            ) : (
              <a className={cn(ROW, ROW_ON)} href={to(l)}>
                <RowText label={optionLabel(l, plan, h)} desc={optionDesc(l, plan, h)} />
                <Icon name="chev" size={18} className="flex-none text-muted-foreground" />
              </a>
            )}
          </li>
        ))}
        {folded && (
          <li>
            <button type="button" className={cn(ROW, ROW_ON)} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
              <RowText label="替换现有套餐" desc="链接不变，原套餐没用完的部分抵钱" />
              <Icon name="chev" size={18} className={cn('flex-none text-muted-foreground transition-transform', expanded ? '-rotate-90' : 'rotate-90')} />
            </button>
            <Reveal open={expanded}>
              <ul role="list" aria-label="选择要替换的套餐" className="divide-y divide-border border-t border-border bg-sunken">
                {subs.map((s) => (
                  <li key={s.id}>
                    <a className={cn(ROW, ROW_ON, 'hover:bg-sunken-2')} href={to(changes.find((l) => l.subscription_id === s.id)!)}>
                      <Source sub={s} h={h} />
                      <Icon name="chev" size={18} className="flex-none text-muted-foreground" />
                    </a>
                  </li>
                ))}
              </ul>
            </Reveal>
          </li>
        )}
      </ul>
      {usable.length === 0 && (
        <div className="mt-4">
          <Btn href={href('/subs')} tone="soft">去我的套餐</Btn>
        </div>
      )}
    </div>
  )
}

function Source({ sub, h }: { sub: Subscription; h: Holdings }) {
  const tail = h.naming.tail(sub)
  const desc = sub.label ? sub.plan_name : tail && `链接尾号 ${tail}`
  const remaining = trafficSummary(pickTrafficQuota(sub.quotas))?.remaining
  const state = !isLive(sub) ? '已过期' : remaining === null ? '流量不限' : remaining !== undefined ? `剩余 ${compactBytes(remaining)}` : ''
  return <RowText label={h.naming.sn(sub)} desc={[desc, state].filter(Boolean).join(' · ')} />
}

function LandingSkeleton() {
  return (
    <SkeletonOf label="可选项加载中">
      <div className="mb-3 text-body font-semibold">你想如何购买？</div>
      <div className={LIST}>
        {['a', 'b', 'c'].map((k) => (
          <div key={k} className={ROW}>
            <RowText label="另开一份" desc="新链接，现有套餐不受影响" />
          </div>
        ))}
      </div>
    </SkeletonOf>
  )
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
      return '新链接，现有套餐不受影响'
    case 'renew':
      return expired ? '已过期，续上马上恢复，链接不变' : '链接不变，到期日往后延'
    case 'stack': {
      const once = plan.kind === 'one_time'
      const days = plan.prices[0]?.validity_days ?? null
      if (once && (s?.permanent || days === null)) return '总流量加上，链接不变'
      return '总流量加上，天数顺延，链接不变'
    }
    case 'change':
      return expired ? '已过期，换完马上恢复，链接不变' : '链接不变，原套餐没用完的部分抵钱'
  }
}

/** 只有一个去处：直接换成确认页的地址，不留一条历史 */
function AutoLanding({ option, planId, price }: { option: Landing; planId: string; price: string | null }) {
  useEffect(() => {
    const [path, search] = landingHref(planId, option, price).slice(1).split('?')
    navigate(path ?? '', { query: Object.fromEntries(new URLSearchParams(search)), replace: true })
  }, [option, planId, price])
  return <LandingSkeleton />
}
