// 分销中心「兑换码」标签

import { useState } from 'react'
import { Input } from '@/components/ui/input'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { formatDate, formatMoney } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { Checkbox, Empty, FilterTabs, IconClose, Menu, Tag } from '../../../ui'
import { Btn, Icon, Num } from '../../kit'
import { useSiteTimeZone, type ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { Fold } from './Fold'
import { GIFT_STATUS_TEXT, GIFT_STATUS_TONE, giftMask, giftPickable, giftStatusText, giftTailQuery, giftWhen, isFullGiftCode } from './gift-logic'
import { GiftDomain } from './GiftDomain'
import { GiftRevealSheet, GiftVoidSheet, type RevealCard } from './GiftSheets'
import { useDomain, useGiftBatches, useGiftCards, useGiftLookup } from './queries'
import { giftStatusSchema, type GiftCard, type GiftStatus } from './schemas'
import css from './SubsTab.module.css'

const FILTERS: readonly (GiftStatus | '')[] = ['', 'stock', 'revealed', 'redeemed', 'voided']
const LIST = 'divide-y divide-border rounded-2xl border border-border bg-card'

/** fresh 是刚生成的一批：打开本页就弹出取卡密，关掉后调 onFreshDone */
export function GiftTab({ me, onOpen, onManage, fresh, onFreshDone }: { me: ResellerMe; onOpen: () => void; onManage: (id: string) => void; fresh: RevealCard[] | null; onFreshDone: () => void }) {
  const active = me.status === 'active'
  const domain = useDomain()
  const lookup = useGiftLookup()
  const { query } = useHashLocation()
  const status = giftStatusSchema.safeParse(query.get('gift')).data ?? ''
  // 查找框一个管两样：尾号当场筛列表；完整兑换码查它开出的订阅。兑换码等于口令，不写进地址
  const [q, setQ] = useState('')
  const full = isFullGiftCode(q)
  // 完整码没查到订阅时按尾号筛出那一张，看得到它现在是什么状态
  const tail = full && !lookup.isError ? '' : giftTailQuery(q)
  const cards = useGiftCards({ status, tail }, true)
  const batches = useGiftBatches(true)
  const tz = useSiteTimeZone()
  const [sel, setSel] = useState<Set<string>>(new Set())
  const [revealing, setRevealing] = useState<GiftCard[] | null>(null)
  const [voiding, setVoiding] = useState<GiftCard[] | null>(null)

  if (cards.isError) return <LoadError error={cards.error} what="兑换码" onRetry={() => void cards.refetch()} />
  if (cards.isPending) return <GiftSkeleton />
  const page = cards.data
  const all = Object.values(page.counts).reduce((a, n) => a + n, 0)
  const pickable = page.items.filter((c) => giftPickable(c.status))
  const picked = pickable.filter((c) => sel.has(c.id))
  const allPicked = pickable.length > 0 && picked.length === pickable.length
  const url = domain.data?.redeem_url ?? page.redeem_url
  const entry = (
    <div className="mt-4 rounded-2xl border border-border bg-card px-4 py-3">
      <GiftDomain active={active} url={url} platform={page.platform_redeem_url} query={domain} />
    </div>
  )
  const clear = () => setSel(new Set())
  const search = (next: string) => {
    setQ(next)
    lookup.reset()
    clear()
  }
  const toggle = (c: GiftCard) =>
    setSel((s) => {
      const n = new Set(s)
      if (n.has(c.id)) n.delete(c.id)
      else n.add(c.id)
      return n
    })

  if (all === 0) {
    return (
      <div data-slot="reseller-gift">
        {entry}
        <Empty
          className="mt-4"
          icon={<Icon name="gift" />}
          title="还没有兑换码"
          description="生成不扣款，客户兑换时才扣。"
          action={
            active && me.enabled && me.gift_released ? (
              <Btn tone="soft" size="sm" onClick={onOpen}>
                生成第一批
              </Btn>
            ) : undefined
          }
        />
      </div>
    )
  }

  return (
    <div data-slot="reseller-gift">
      {entry}

      <div className="sticky top-0 z-[3] has-[[aria-expanded=true]]:z-[60] mt-2 flex flex-col gap-2 bg-background py-2 [--h-control-sm:40px]">
        {picked.length > 0 ? (
          <div className="flex min-h-10 animate-enter items-center gap-2 text-label whitespace-nowrap" role="toolbar" aria-label="勾选的兑换码">
            <button type="button" className="grid size-10 cursor-pointer place-items-center rounded-lg text-muted-foreground hover:bg-sunken-2 hover:text-foreground" aria-label="取消选择" onClick={clear}>
              <IconClose size={16} />
            </button>
            <b className="font-semibold">
              已选 <Num>{picked.length}</Num> 张
            </b>
            {!allPicked && (
              <Btn size="sm" tone="text" aria-label={`全选能取出的 ${pickable.length} 张`} onClick={() => setSel(new Set(pickable.map((c) => c.id)))}>
                全选
              </Btn>
            )}
            <span className="ml-auto flex items-center gap-4">
              <button type="button" disabled={!active} className="min-h-10 cursor-pointer font-semibold text-destructive hover:underline disabled:cursor-not-allowed disabled:opacity-50" onClick={() => setVoiding(picked)}>
                作废
              </button>
              <Btn size="sm" disabled={!active} onClick={() => setRevealing(picked)}>
                取出
              </Btn>
            </span>
          </div>
        ) : (
          <form
            className="flex min-h-10 items-center gap-2"
            role="search"
            onSubmit={(e) => {
              e.preventDefault()
              if (!full || lookup.isPending) return
              lookup.mutate(q.trim(), { onSuccess: (r) => onManage(r.subscription_id) })
            }}
          >
            <div className="relative min-w-0 flex-1">
              <span aria-hidden="true" className="pointer-events-none absolute top-0 left-0 grid size-10 place-items-center text-muted-foreground">
                <Icon name="search" size={18} />
              </span>
              <Input
                enterKeyHint="search"
                autoComplete="off"
                aria-label="按尾号筛选，或用完整兑换码查订阅"
                placeholder="尾号，或完整兑换码"
                className={cn('h-10 rounded-xl bg-card pl-10 text-body md:text-label', q !== '' && 'pr-10')}
                value={q}
                disabled={lookup.isPending}
                onChange={(e) => search(e.target.value)}
              />
              {q !== '' && (
                <button type="button" aria-label="清除查找" className="absolute top-0 right-0 grid size-10 cursor-pointer place-items-center text-muted-foreground hover:text-foreground" onClick={() => search('')}>
                  <IconClose size={14} />
                </button>
              )}
            </div>
            {full && (
              <Btn type="submit" size="sm" busy={lookup.isPending}>
                查订阅
              </Btn>
            )}
          </form>
        )}
        {/* 按尾号找时各状态的张数和列表对不上，藏起来但留着位置 */}
        <div className={cn('overflow-x-auto no-scrollbar', tail && '[&_[role=radio]>span+span]:invisible')}>
          <FilterTabs
            label="按状态"
            value={status}
            onChange={(v) => {
              navigate('/reseller', { query: { ...Object.fromEntries(query), gift: v }, replace: true })
              clear()
            }}
            items={FILTERS.map((f) => ({ value: f, label: f ? GIFT_STATUS_TEXT[f] : '全部', count: f ? (page.counts[f] ?? 0) : all }))}
          />
        </div>
      </div>

      {page.items.length === 0 ? (
        <Empty title={tail ? `没有尾号为 ${tail} 的兑换码` : '这个状态下没有兑换码'} />
      ) : (
        <ul aria-busy={cards.isPlaceholderData || undefined} className={cn(LIST, 'mt-1 stagger-enter transition-opacity duration-150 aria-busy:opacity-50')}>
          {page.items.map((c) => (
            <GiftRow
              key={c.id}
              card={c}
              name={giftMask(page.prefix, c.tail)}
              active={active}
              picked={giftPickable(c.status) && sel.has(c.id)}
              onPick={() => toggle(c)}
              onReveal={() => setRevealing([c])}
              onVoid={() => setVoiding([c])}
              onManage={onManage}
            />
          ))}
        </ul>
      )}
      {lookup.error && (
        <p role="alert" className="mt-2 animate-enter text-label text-destructive">
          {lookup.error.message}
        </p>
      )}
      {page.total > page.items.length && <p className="mt-2 text-label text-muted-foreground">只显示最新的 {page.items.length} 张，更早的按尾号找。</p>}

      <div className={cn(LIST, 'mt-6 *:px-4')}>
        <Fold title="生成记录" hint={batches.data ? `${batches.data.total} 批` : undefined}>
          {batches.isError ? (
            <LoadError error={batches.error} what="生成记录" onRetry={() => void batches.refetch()} />
          ) : (
            <ul className="divide-y divide-border">
              {(batches.data?.items ?? []).map((b) => (
                <li key={b.id} className="flex flex-wrap justify-between gap-x-4 py-2">
                  <span className="text-foreground">
                    <b className="font-semibold">
                      {b.plan_name} × {b.count}
                    </b>
                    {!b.pay_on_redeem && ` · 旧卡开卡扣款 ${formatMoney(b.total)}`}
                  </span>
                  <span className="tabular-nums">
                    {formatDate(b.created_at, tz)} · {b.pay_on_redeem ? '当时参考价' : '单价'} {formatMoney(b.unit_price)}
                  </span>
                  <span className="w-full">
                    {(['stock', 'revealed', 'redeemed', 'voided'] as const)
                      .filter((k) => b[k] > 0)
                      .map((k) => `${giftStatusText(k, b.pay_on_redeem)} ${b[k]}`)
                      .join(' · ')}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </Fold>
        <Fold title="买家来问怎么办">
          <p>
            <b className="font-semibold text-foreground">链接丢了：</b>核对购买记录，用完整兑换码查到订阅，把链接重新发给他。
          </p>
          <p>
            <b className="font-semibold text-foreground">兑换不了：</b>先核对兑换码，再看你的余额、今天还能开几份、套餐是否在售。还不行就提交工单，写明尾号。
          </p>
        </Fold>
      </div>

      <GiftRevealSheet
        cards={fresh ?? revealing}
        fresh={fresh !== null}
        redeemUrl={url}
        onClose={() => {
          if (fresh) onFreshDone()
          setRevealing(null)
          clear()
        }}
      />
      <GiftVoidSheet
        cards={voiding}
        onClose={() => {
          setVoiding(null)
          clear()
        }}
      />
    </div>
  )
}

function GiftRow({ card: c, name, active, picked, onPick, onReveal, onVoid, onManage }: {
  card: GiftCard
  name: string
  active: boolean
  picked: boolean
  onPick: () => void
  onReveal: () => void
  onVoid: () => void
  onManage: (id: string) => void
}) {
  const can = giftPickable(c.status)
  const tz = useSiteTimeZone()
  return (
    <li className={cn('flex min-h-16 items-center gap-3 py-2 pr-1 pl-3 transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl sm:pl-4', picked && 'bg-brand-soft')}>
      <Checkbox aria-label={`选择 ${name}`} checked={picked} disabled={!can} onChange={onPick} />
      <div className="min-w-0 flex-1 text-label">
        <span className="flex flex-wrap items-center gap-x-2">
          <b className="font-mono text-body font-semibold">{name}</b>
          <Tag tone={GIFT_STATUS_TONE[c.status]}>{giftStatusText(c.status, c.pay_on_redeem)}</Tag>
        </span>
        <span className="block text-muted-foreground">
          {c.plan_name}
          {!(c.pay_on_redeem && c.status !== 'redeemed') && ` · 已扣 ${formatMoney(c.unit_price)}`} · {giftWhen(c, (iso) => formatDate(iso, tz))}
        </span>
      </div>
      {c.status === 'redeemed' && c.subscription_id && (
        <Btn size="sm" tone="text" className="mr-3" aria-label={`管理 ${name} 的订阅`} onClick={() => onManage(c.subscription_id!)}>
          管理订阅
        </Btn>
      )}
      {can && active && (
        <>
          <Btn size="sm" tone="text" aria-label={`${c.status === 'stock' ? '取出' : '查看'} ${name}`} onClick={onReveal}>
            {c.status === 'stock' ? '取出' : '查看'}
          </Btn>
          <Menu
            label={`${name} 的更多操作`}
            triggerLabel={`${name} 的更多操作`}
            triggerClassName={`${css.more} ${css.moreRow}`}
            trigger={<span aria-hidden>⋯</span>}
            align="end"
            entries={[{ key: 'void', label: '作废', danger: true, onSelect: onVoid }]}
          />
        </>
      )}
    </li>
  )
}

function GiftSkeleton() {
  return (
    <SkeletonOf label="兑换码加载中">
      <div className="mt-4 h-17 rounded-2xl border border-border bg-card px-4 py-3 text-label">
        <p>兑换地址</p>
        <p>https://example.com/redeem</p>
      </div>
      <div className="mt-4 h-10 rounded-xl bg-foreground/[0.06]" />
      <div className="mt-2 mb-3 h-10 rounded-xl bg-foreground/[0.06] sm:w-80" />
      <ul className={LIST}>
        {['a', 'b', 'c', 'd'].map((k) => (
          <li key={k} className="flex min-h-16 items-center justify-between py-2 pr-14 pl-11 text-label">
            <span>
              <b className="block text-body">PD-…-0000</b>
              <span className="block">标准版 · 开于 2026-01-01</span>
            </span>
            <span>取出</span>
          </li>
        ))}
      </ul>
    </SkeletonOf>
  )
}
