import type { ReactNode } from 'react'
import { buttonVariants } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { Icon } from '../../kit'

// ---------------------------------------------------------------------------
// 选购卡：按时间、一次性、独立节点三个页签，和「再买一份」页，卖的东西都用这一种卡（design-spec 第 5 节）。
// 桌面并排成网格，各卡的名称、价格、按钮、要点四行对齐（子网格）；手机一列，从上到下同一条左边线：名称、价格、要点、按钮。
// ---------------------------------------------------------------------------

export interface OfferBadge {
  text: string
  /** soft = 你在用（主题色浅底）、solid = 推荐（主题色实底）、warn = 要注意（已暂停） */
  tone: 'soft' | 'solid' | 'warn'
}

export interface OfferFact {
  key: string
  content: ReactNode
}

export interface OfferCardProps {
  /** section 的 id（页面内锚点） */
  id: string
  title: string
  badge?: OfferBadge | null
  description?: ReactNode
  /** 大价格：amount 不带 ¥，没有价为 null（画「—」）；整项为 null 时这一格只写 alt（后台直接给的节点没有价） */
  price: { amount: string | null; unit: string } | null
  /** 价格下的一行小字：折合每月、有效期、用到哪天 */
  alt?: ReactNode
  /** 价格旁的省钱标签，如「省 ¥109」；没省为 null */
  save?: string | null
  /** 按钮（OfferAction）；不能买也不能续的不给 */
  action?: ReactNode
  /** 按钮下的小字 */
  note?: ReactNode
  facts: readonly OfferFact[]
  /** 要点下的一行小字，如「下期起每期 200G」 */
  factsNote?: ReactNode
  /** 正在用的这一款：主题色描边 */
  current?: boolean
}

const BADGE_TONE: Readonly<Record<OfferBadge['tone'], string>> = {
  soft: 'bg-brand/10 text-brand',
  solid: 'bg-primary text-primary-foreground',
  warn: 'bg-warn/10 text-warn',
}

/**
 * 一组选购卡的网格。换页签时整组重挂（调用方给 key），卡片依次进场；进场期间照样能点。
 * 进场是 CSS 动画（stagger-enter，合成线程播）：换页签的那一刻主线程正忙着挂新卡片，JS 动画会在这时掉帧。
 * still：不做进场（骨架里用：量位置时卡片得已经在原位）
 */
export function OfferGrid({ children, className, still = false }: { children: ReactNode; className?: string; still?: boolean }) {
  return (
    <div data-slot="offers" className={cn('grid grid-cols-1 gap-x-4 sm:grid-cols-2 lg:grid-cols-3', !still && 'stagger-enter', className)}>
      {children}
    </div>
  )
}

export function OfferCard({ id, title, badge, description, price, alt, save, action, note, facts, factsNote, current = false }: OfferCardProps) {
  const hasAction = Boolean(action) || Boolean(note)
  return (
    <section
      id={id}
      className={cn(
        'mb-3 grid grid-cols-1 gap-y-4 rounded-2xl border bg-card p-5 transition-[translate,box-shadow] duration-200',
        'sm:row-span-4 sm:mb-4 sm:gap-y-5 sm:p-6 sm:hover:-translate-y-0.5 sm:hover:shadow-[var(--shadow)] sm:supports-[grid-template-rows:subgrid]:grid-rows-subgrid',
        current ? 'border-primary ring-1 ring-primary' : 'border-border',
      )}
    >
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <h3 className="text-lg font-semibold">{title}</h3>
          {badge && <span className={cn('rounded-full px-2 py-0.5 text-xs font-medium', BADGE_TONE[badge.tone])}>{badge.text}</span>}
        </div>
        {description && <div className="mt-1 text-sm text-muted-foreground">{description}</div>}
      </div>

      <div>
        {price ? (
          <>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Price amount={price.amount} unit={price.unit} />
              {save && <span className="num rounded-md bg-brand-soft px-2 py-0.5 text-label font-semibold whitespace-nowrap text-brand">{save}</span>}
            </div>
            {alt && <div className="mt-1 text-sm text-muted-foreground">{alt}</div>}
          </>
        ) : (
          // 没有价（后台直接给的、长期有效的）：状态顶在价格的位置上，字号小一档
          alt && <div className="text-xl font-semibold sm:text-2xl sm:leading-10">{alt}</div>
        )}
      </div>

      {/* 手机上按钮排到要点后面（先看清再点），桌面在价格下面 */}
      {hasAction && (
        <div className="order-last sm:order-none">
          {action}
          {note && <p className={cn('text-xs text-muted-foreground', action ? 'mt-2 text-center' : 'sm:pt-1')}>{note}</p>}
        </div>
      )}

      {/* 没有按钮的卡：要点顶上来占掉按钮那一行，空白留在卡片底部 */}
      <div className={cn('border-t border-border pt-4 sm:pt-5', !hasAction && 'sm:row-span-2')}>
        <ul className="flex flex-col gap-y-2 text-sm sm:gap-y-2.5">
          {facts.map((f) => (
            <li key={f.key} className="flex items-start gap-2 [&_b]:font-semibold">
              <Icon name="check" size={16} className="mt-0.5 text-brand" />
              {f.content}
            </li>
          ))}
        </ul>
        {factsNote && <p className="mt-2 text-xs text-muted-foreground sm:mt-3">{factsNote}</p>}
      </div>
    </section>
  )
}

/**
 * 大价格「¥59 / 月」。数字变了（切付款时长）时新数字自下淡入：用重挂（key）触发 CSS 进场动画。
 */
function Price({ amount, unit }: { amount: string | null; unit: string }) {
  return (
    <div className="flex items-baseline gap-1">
      <span className="text-lg font-semibold sm:text-xl">¥</span>
      <span key={amount ?? '—'} className="num inline-block animate-enter text-3xl font-semibold tracking-tight sm:text-4xl">
        {amount ?? '—'}
      </span>
      <span className="text-sm whitespace-nowrap text-muted-foreground">{unit}</span>
    </div>
  )
}

export interface OfferActionProps {
  href: string
  /** 主按钮（推荐的、在用的那款）；其余是描边按钮 */
  primary?: boolean
  id?: string
  'aria-label'?: string
  children: ReactNode
}

/** 卡上的按钮：去确认页的链接，画成按钮的样子 */
export function OfferAction({ href, primary = false, children, ...rest }: OfferActionProps) {
  return (
    <a href={href} data-slot="button" className={cn(buttonVariants({ variant: primary ? 'default' : 'outline' }), 'h-11 w-full rounded-xl text-[15px]', !primary && 'bg-card')} {...rest}>
      {children}
    </a>
  )
}

// 骨架用的样例：字数与常见套餐相当，只用来占位置，不会被看到
const SAMPLE_FACTS: readonly OfferFact[] = [
  { key: 'traffic', content: <span>每期 500G 流量</span> },
  { key: 'devices', content: <span>5 台设备同时用</span> },
  { key: 'speed', content: <span>不限速</span> },
]

/** 三张样例选购卡，放进 SkeletonOf 当加载骨架：不做进场，量位置时卡片已经在原位 */
export function SampleOffers() {
  return (
    <OfferGrid still>
      {['a', 'b', 'c'].map((k) => (
        <OfferCard
          key={k}
          id={`offer-sample-${k}`}
          title="套餐名称"
          description="一句话说明这个套餐适合谁"
          price={{ amount: '00', unit: '/ 月' }}
          facts={SAMPLE_FACTS}
          action={<OfferAction href="#">购买</OfferAction>}
        />
      ))}
    </OfferGrid>
  )
}
