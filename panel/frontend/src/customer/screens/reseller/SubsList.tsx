// 分销中心「我卖出的订阅」的列表：卡片或紧凑行，只管画；动作由 SubsTab 给（弹层也开在 SubsTab，一页只有一份）

import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { Checkbox, EmptyValue, Menu, Tag, Truncate, type MenuEntry } from '../../../ui'
import { Btn } from '../../kit'
import { linkHost, linkTail } from '../../import/logic'
import { listTag, remainText, remainTone, shortId, trafficRatio, trafficShort, trafficText } from './logic'
import type { ResellerItem } from './schemas'
import css from './SubsTab.module.css'
import type { ListView } from './view-pref'

export interface ItemOps {
  detail: () => void
  /** 没有可复制的内容、不能续费时为 null */
  copy: (() => void) | null
  /** 只复制链接；已停用的没有链接 */
  copyLink: (() => void) | null
  renew: (() => void) | null
  /** 不常用、会改东西的：重置链接、暂停或恢复、销毁 */
  rare: readonly { key: string; label: string; danger?: boolean; onSelect: () => void }[]
}

interface ItemProps {
  item: ResellerItem
  ops: ItemOps
  picked: boolean
  onPick: () => void
}

export function SubsList({ view, items, busy = false, opsOf, isPicked, onPick }: {
  view: ListView
  items: readonly ResellerItem[]
  /** 换了筛选、新结果还没回来：旧列表调暗，看得出在查 */
  busy?: boolean
  opsOf: (item: ResellerItem) => ItemOps
  isPicked: (id: string) => boolean
  onPick: (item: ResellerItem) => void
}) {
  const Item = view === 'compact' ? ItemRow : ItemCard
  return (
    // 换显示方式时换 key 重挂：一份份重新进场，不是原地变形
    <ul
      key={view}
      data-slot="reseller-list"
      aria-busy={busy || undefined}
      className={cn(
        'mb-4 stagger-enter transition-opacity duration-150 aria-busy:opacity-50',
        view === 'compact' ? 'divide-y divide-border rounded-2xl border border-border bg-card' : 'grid grid-cols-1 gap-3 sm:grid-cols-[repeat(auto-fill,minmax(280px,1fr))]',
      )}
    >
      {items.map((item) => (
        <Item key={item.id} item={item} ops={opsOf(item)} picked={isPicked(item.id)} onPick={() => onPick(item)} />
      ))}
    </ul>
  )
}

const titleOf = (item: ResellerItem) => item.label || item.plan_name
export const TONE_CLASS = { bad: 'text-destructive', warn: 'text-warn', '': '' } as const

function StateTag({ item }: { item: ResellerItem }) {
  const { tone, text } = listTag(item)
  return (
    <span className="flex flex-none">
      <Tag tone={tone}>{text}</Tag>
    </span>
  )
}

/** 链接只露域名和尾号（令牌等于口令，截图常被发出去），整条经「复制链接」或详情拿 */
function LinkText({ item, className }: { item: ResellerItem; className?: string }) {
  return (
    <span className={cn('min-w-0 truncate text-muted-foreground', className)}>
      {item.link ? `${linkHost(item.link)}/…${linkTail(item.link)}` : item.state === 'ended' ? '链接已失效' : '暂时没有链接'}
    </span>
  )
}

function Email({ item, className }: { item: ResellerItem; className?: string }) {
  return (
    <span className={cn('block truncate text-label text-muted-foreground', className)} title={item.account_email || undefined}>
      {item.account_email || '还没有客户账号'}
    </span>
  )
}

/** 流量条：用到九成变红；不能点，所以不用品牌色。不限流量没有比例可画，同一个位置画一条细线，下面的内容不会往上错一行 */
export function Meter({ item, className }: { item: ResellerItem; className?: string }) {
  const ratio = trafficRatio(item)
  if (ratio === null) return <span aria-hidden="true" className={cn('block h-1 border-t border-border', className)} />
  return (
    <span aria-hidden="true" className={cn('block h-1 overflow-hidden rounded-full bg-sunken-2', className)}>
      <span className={cn('block h-full rounded-full', ratio >= 0.9 ? 'bg-destructive' : 'bg-muted-foreground')} style={{ width: ratio > 0 ? `${Math.max(2, ratio * 100)}%` : 0 }} />
    </span>
  )
}

/** 卡片：每一样东西在每种状态下都在同一个位置。没有的（停用后的链接、不限的流量）写明没有，不空着，也不让别的东西挪过去补位 */
function ItemCard({ item, ops, picked, onPick }: ItemProps) {
  const title = titleOf(item)
  return (
    <li className={cn('flex min-w-0 flex-col rounded-2xl border bg-card px-4 pt-4 pb-2 text-label transition-[border-color,box-shadow] duration-150 sm:hover:shadow-[var(--shadow)]', picked ? 'border-primary' : 'border-border')}>
      <div className="flex min-h-8 min-w-0 items-center gap-2">
        <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={onPick} />
        <button type="button" className="min-w-0 flex-1 cursor-pointer truncate text-left text-body font-semibold hover:text-brand" title={`${title} · #${shortId(item.id)}`} onClick={ops.detail}>
          {title}
        </button>
        {ops.rare.length > 0 && (
          <Menu label={`「${title}」的更多操作`} triggerLabel={`「${title}」的更多操作`} triggerClassName={css.more} trigger={<span aria-hidden>⋯</span>} align="end" entries={ops.rare} />
        )}
      </div>
      <div className="mt-1 flex items-center gap-2">
        <StateTag item={item} />
        {item.state !== 'ended' && <span className={cn('min-w-0 truncate font-semibold', TONE_CLASS[remainTone(item)])}>{remainText(item)}</span>}
      </div>
      <Email item={item} className="mt-2" />
      <div className="mt-4 flex justify-between gap-3 text-muted-foreground">
        <Truncate text={item.plan_name} />
        <span className="flex-none tabular-nums" title={trafficText(item)}>
          {trafficShort(item)}
        </span>
      </div>
      <Meter item={item} className="mt-2" />
      <div className="mt-2 flex min-h-8 items-center justify-between gap-3">
        <LinkText item={item} />
        {ops.copyLink && (
          <Btn tone="text" size="sm" onClick={ops.copyLink} aria-label={`复制「${title}」的链接`}>
            复制链接
          </Btn>
        )}
      </div>
      <div className={css.cardActs}>
        <Btn tone="text" size="sm" onClick={ops.detail}>
          详情
        </Btn>
        {ops.renew && (
          <Btn tone="text" size="sm" onClick={ops.renew}>
            续费
          </Btn>
        )}
        {ops.copy && (
          <Btn tone="text" size="sm" className={css.copyAll} onClick={ops.copy} aria-label={`复制「${title}」的账号、密码和链接`}>
            复制全部
          </Btn>
        )}
      </div>
    </li>
  )
}

/**
 * 紧凑行：点整行看详情，「⋯」里是全部动作。电脑上到期、流量、链接、复制各是一栏，这一份没有的那一栏空着、不让后面的往前挪；
 * 手机上名字与状态一行、账号与到期一行、流量一行，复制在「⋯」里
 */
function ItemRow({ item, ops, picked, onPick }: ItemProps) {
  const title = titleOf(item)
  const ended = item.state === 'ended'
  const entries: MenuEntry[] = [
    { key: 'detail', label: '详情', onSelect: ops.detail },
    ...(ops.copyLink ? [{ key: 'copy-link', label: '复制链接', onSelect: ops.copyLink }] : []),
    ...(ops.copy ? [{ key: 'copy', label: '复制账号、密码和链接', onSelect: ops.copy }] : []),
    ...(ops.renew ? [{ key: 'renew', label: '续费', onSelect: ops.renew }] : []),
    ...ops.rare,
  ]
  return (
    <li className={cn('flex items-center gap-2 pl-3 transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl sm:pl-4', picked ? 'bg-brand-soft' : 'hover:bg-muted')}>
      <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={onPick} />
      <button type="button" className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 py-3 text-left sm:gap-4" onClick={ops.detail} aria-label={`「${title}」的详情`}>
        <span className="min-w-0 flex-1">
          <span className="flex items-center justify-between gap-2 sm:justify-start">
            <b className="min-w-0 text-body font-semibold wrap-anywhere sm:truncate">{title}</b>
            <StateTag item={item} />
          </span>
          <span className="mt-1 flex justify-between gap-2 sm:mt-0">
            <Email item={item} className="min-w-0" />
            {!ended && <span className={cn('flex-none text-label font-semibold sm:hidden', TONE_CLASS[remainTone(item)])}>{remainText(item)}</span>}
          </span>
          <span className="mt-1 flex items-center gap-3 text-label text-muted-foreground sm:hidden">
            <Meter item={item} className="flex-1" />
            <span className="flex-none tabular-nums">{trafficShort(item)}</span>
          </span>
        </span>
        <span className="hidden w-28 flex-none text-label sm:block">
          {ended ? <EmptyValue className="block" /> : <span className={cn('block font-semibold', TONE_CLASS[remainTone(item)])}>{remainText(item)}</span>}
          <span className="block truncate text-muted-foreground" title={item.plan_name}>
            {item.plan_name}
          </span>
        </span>
        <span className="hidden w-28 flex-none text-label text-muted-foreground sm:block">
          <span className="block tabular-nums" title={trafficText(item)}>
            {trafficShort(item)}
          </span>
          <Meter item={item} className="mt-2" />
        </span>
      </button>
      <span className="ml-2 hidden w-44 flex-none text-label lg:block">
        <LinkText item={item} className="block" />
        {/* 没有链接时这一行留着高度，上面那行字和左边几栏的第一行对齐 */}
        <span className="block min-h-[1lh]">
          {ops.copyLink && (
            <Btn tone="text" size="sm" onClick={ops.copyLink} aria-label={`复制「${title}」的链接`}>
              复制链接
            </Btn>
          )}
        </span>
      </span>
      <span className="hidden w-16 flex-none text-right sm:block">
        {ops.copy && (
          <Btn tone="text" size="sm" onClick={ops.copy} aria-label={`复制「${title}」的账号、密码和链接`}>
            复制全部
          </Btn>
        )}
      </span>
      <Menu label={`「${title}」的操作`} triggerLabel={`「${title}」的操作`} triggerClassName={`${css.more} ${css.moreRow}`} trigger={<span aria-hidden>⋯</span>} align="end" entries={entries} />
    </li>
  )
}

/**
 * 样例列表，放进 SkeletonOf 当加载骨架：行高与每行字的位置照 ItemCard / ItemRow。
 * 不直接渲染它们：那里整行是一个按钮，会量成一整块灰；状态标签和流量条带颜色，也不该在数据到之前出现。
 */
export function SampleSubs({ view }: { view: ListView }) {
  const keys = ['a', 'b', 'c', 'd']
  const track = 'block h-1 rounded-full bg-sunken-2'
  if (view === 'compact') {
    return (
      <ul className="divide-y divide-border rounded-2xl border border-border bg-card">
        {keys.map((k) => (
          <li key={k} className="flex items-center gap-4 py-3 pr-14 pl-10 sm:pl-11">
            <span className="min-w-0 flex-1">
              <span className="flex min-h-6.5 items-center justify-between gap-2 text-body sm:justify-start">
                <b>A20260101</b>
                <span className="text-label">使用中</span>
              </span>
              <span className="mt-1 flex justify-between gap-2 text-label sm:mt-0">
                <span className="truncate">name-000001@example.com</span>
                <span className="flex-none sm:hidden">剩 30 天</span>
              </span>
              <span className="mt-1 flex items-center gap-3 text-label sm:hidden">
                <span className={cn(track, 'flex-1')} />
                <span>40G / 100G</span>
              </span>
            </span>
            <span className="hidden w-28 text-label sm:block">
              <span className="block">剩 30 天</span>
              <span className="block">标准版</span>
            </span>
            <span className="hidden w-28 text-label sm:block">
              <span className="block">40G / 100G</span>
              <span className={cn(track, 'mt-2')} />
            </span>
            <span className="hidden w-44 text-label lg:block">
              <span className="block">sub.example.com/…0000</span>
              <span className="block">复制链接</span>
            </span>
            <span className="hidden w-16 text-right text-label sm:block">复制全部</span>
          </li>
        ))}
      </ul>
    )
  }
  return (
    <ul className="grid grid-cols-1 gap-3 sm:grid-cols-[repeat(auto-fill,minmax(280px,1fr))]">
      {keys.map((k) => (
        <li key={k} className="rounded-2xl border border-border bg-card px-4 pt-4 pb-2 text-label">
          <span className="flex h-8 items-center">
            <b className="text-body">A20260101</b>
          </span>
          <span className="mt-1 flex h-6.5 items-center gap-2">
            <span>使用中</span>
            <span>剩 30 天</span>
          </span>
          <span className="mt-2 block">name-000001@example.com</span>
          <span className="mt-4 flex justify-between">
            <span>标准版</span>
            <span>40G / 100G</span>
          </span>
          <span className={cn(track, 'mt-2')} />
          <span className="mt-2 flex h-8 items-center justify-between">
            <span>sub.example.com/…0000</span>
            <span>复制链接</span>
          </span>
          <span className="flex h-10 items-center gap-5">
            <span>详情</span>
            <span>续费</span>
            <span className="ml-auto">复制全部</span>
          </span>
        </li>
      ))}
    </ul>
  )
}

export function SubsListSkeleton({ view }: { view: ListView }) {
  return (
    <SkeletonOf label="订阅列表加载中">
      <SampleSubs view={view} />
    </SkeletonOf>
  )
}
