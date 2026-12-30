// 分销中心「订阅」标签：工具条（搜索、筛选、导出、状态）、列表，以及每份的动作和它们的弹层

import { useEffect, useRef, useState } from 'react'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'
import { copyText } from '../../../core/clipboard'
import { navigate, useHashLocation } from '../../../core/router'
import { Empty, FilterTabs, IconClose, Menu, Pager, useToast, type FilterTabItem } from '../../../ui'
import { Btn, Icon, Num } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { DetailSheet } from './Detail'
import type { ExportSource } from './Export'
import { DestroyConfirm, RotateSheet } from './ItemSheets'
import { cardText, isPicked, itemActions, NO_SELECTION, pauseAction, pickedCount, STATE_TEXT, togglePick, type Selection } from './logic'
import { RenewSheet } from './RenewSheets'
import { filterFromUrl, filterToUrl, PAGE_SIZE, usePauseLink, usePlanChoices, useResellerList, type ListFilter, type ListSort } from './queries'
import type { ListState, ResellerItem } from './schemas'
import css from './SubsTab.module.css'
import { SubsList, SubsListSkeleton, type ItemOps } from './SubsList'
import { loadView, saveView, type ListView } from './view-pref'

const SORTS: readonly { value: ListSort; label: string }[] = [
  { value: 'new', label: '最近开' },
  { value: 'expire', label: '快到期' },
  { value: 'traffic', label: '流量多' },
]

const VIEWS: readonly { value: ListView; label: string }[] = [
  { value: 'compact', label: '列表' },
  { value: 'card', label: '卡片' },
]

/** 「筛选」菜单里的「只看」：一次一个。已暂停在接口上是状态，别的是快捷筛选 */
const ONLY: readonly { key: string; label: string; /** 选中后写在「筛选」按钮上的短名 */ short?: string; on: Pick<ListFilter, 'state' | 'quick'> }[] = [
  { key: 'soon', label: '3 天内到期', on: { state: '', quick: 'soon' } },
  { key: 'shared', label: '疑似分享（来源多）', short: '疑似分享', on: { state: '', quick: 'shared' } },
  { key: 'paused', label: '已暂停', on: { state: 'paused', quick: '' } },
]

/** 列表 / 卡片：记在本机（view-pref） */
function useListView(): [ListView, (v: ListView) => void] {
  const [view, setView] = useState<ListView>(loadView)
  return [
    view,
    (v) => {
      setView(v)
      saveView(v)
    },
  ]
}

/** 列表头滚出屏幕上方时显示「回到顶部」（不管外面是哪个元素在滚） */
function useScrolledPast(enabled: boolean) {
  const ref = useRef<HTMLDivElement>(null)
  const [past, setPast] = useState(false)
  useEffect(() => {
    const el = ref.current
    if (!enabled || !el || typeof IntersectionObserver !== 'function') {
      setPast(false)
      return
    }
    const io = new IntersectionObserver(([e]) => setPast(e !== undefined && !e.isIntersecting && e.boundingClientRect.top < 0))
    io.observe(el)
    return () => io.disconnect()
  }, [enabled])
  return { ref, past }
}

type Opened = { kind: 'detail' | 'rotate' | 'destroy'; item: ResellerItem }

export function SubsTab({ me, total, canSell, onOpen, onExport, initialSearch }: {
  me: ResellerMe
  /** 名下一共几份（不看筛选） */
  total: number
  canSell: boolean
  onOpen: () => void
  onExport: (s: ExportSource) => void
  initialSearch: string
}) {
  const toast = useToast()
  const active = me.status === 'active'
  const { query } = useHashLocation()
  const [q, setQ] = useState(initialSearch)
  const [search, setSearch] = useState(initialSearch)
  const [view, setView] = useListView()
  const [sel, setSel] = useState<Selection>(NO_SELECTION)
  const [renewIds, setRenewIds] = useState<string[] | null>(null)
  const [opened, setOpened] = useState<Opened | null>(null)
  const pauseLink = usePauseLink()

  const filter: ListFilter = { ...filterFromUrl(query), q }
  const list = useResellerList(filter, true)
  const choices = usePlanChoices(true)
  const oneTime = new Set((choices.data ?? []).filter((c) => c.kind === 'one_time').map((c) => c.id))

  const listTotal = list.data?.total ?? 0
  const picked = pickedCount(sel, listTotal)
  // 续费只对逐份勾的、能续的；全选是给导出用的（一次续最多 200 份，跨页全选容易超）
  const pickedRenew = sel.all ? [] : [...sel.picked].filter(([, ok]) => ok).map(([id]) => id)
  const scope = { state: filter.state, q, sort: filter.sort, quick: filter.quick }
  const only = ONLY.find((o) => (o.on.quick !== '' ? o.on.quick === filter.quick : o.on.state === filter.state))
  const narrowed = filter.state !== '' || q !== '' || filter.quick !== ''
  const { ref: topRef, past: topPast } = useScrolledPast((list.data?.items.length ?? 0) > 6)

  const go = (next: Omit<ListFilter, 'q'>) => navigate('/reseller', { query: { ...Object.fromEntries(query), ...filterToUrl(next) }, replace: true })
  const change = (next: Partial<Omit<ListFilter, 'q' | 'offset'>>) => {
    go({ ...filter, ...next, offset: 0 })
    setSel(NO_SELECTION)
  }
  const searchFor = (next: string) => {
    // 同一个词再点就重新查，不然点了没反应像坏了（用户 12-19 反馈要回车好几次才跳）
    if (next === q) return void list.refetch()
    setQ(next)
    change({})
  }
  const clearSearch = () => {
    setSearch('')
    if (q !== '') searchFor('')
  }
  const exportPicked = (): ExportSource => (sel.all ? { kind: 'all', filter: scope, excluded: [...sel.excluded] } : { kind: 'picked', ids: [...sel.picked.keys()] })

  // 份数是名下全部的：正在搜索或「只看」时和列表对不上，就藏起来；位置留着，各项不跟着左右挪
  const countsOff = q !== '' || only !== undefined
  const states: readonly FilterTabItem<ListState | ''>[] = [
    { value: '', label: '全部', count: total },
    ...(['live', 'pending', 'expired', 'ended'] as const)
      // 没有已停用的就不列这一项，手机上一行放得下
      .filter((s) => s !== 'ended' || me.counts.ended > 0 || filter.state === 'ended')
      .map((s) => ({ value: s, label: STATE_TEXT[s], count: me.counts[s] })),
  ]

  async function copy(item: ResellerItem) {
    if (await copyText(cardText(item))) toast(item.account_email && !item.account_password ? '已复制账号和链接（客户已改密）' : '已复制')
    else toast('复制失败，请到详情里手动复制', 'danger')
  }

  async function copyLink(item: ResellerItem) {
    if (await copyText(item.link)) toast('链接已复制')
    else toast('复制失败，请到详情里手动复制', 'danger')
  }

  // 暂停 / 恢复订阅链接（12-08）：随时可逆，不再二次确认，结果用提示条说清
  async function togglePause(item: ResellerItem, pause: boolean) {
    if (pauseLink.isPending && pauseLink.variables.id === item.id) return
    try {
      await pauseLink.mutateAsync({ id: item.id, pause })
      toast(pause ? '已暂停：客户 App 更新不到节点，到期时间不变' : '已恢复：客户在 App 里更新一次就能用')
    } catch {
      toast(pause ? '暂停失败，请稍后再试' : '恢复失败，请稍后再试', 'danger')
    }
  }

  const canOf = (item: ResellerItem) => (active ? itemActions(item, oneTime) : { renew: false, rotate: false, destroy: false })

  // 打开续费、重置、销毁时详情自己收起（同一时刻只开一个弹层，免得叠着）
  function opsOf(item: ResellerItem): ItemOps {
    const can = canOf(item)
    const pausing = active ? pauseAction(item) : null
    return {
      detail: () => setOpened({ kind: 'detail', item }),
      copy: cardText(item) !== '' ? () => void copy(item) : null,
      copyLink: item.link !== '' ? () => void copyLink(item) : null,
      renew:
        can.renew && me.enabled
          ? () => {
              setOpened(null)
              setRenewIds([item.id])
            }
          : null,
      rare: [
        ...(can.rotate ? [{ key: 'rotate', label: '重置链接', onSelect: () => setOpened({ kind: 'rotate', item }) }] : []),
        ...(pausing ? [{ key: 'pause', label: pausing === 'pause' ? '暂停链接' : '恢复链接', onSelect: () => void togglePause(item, pausing === 'pause') }] : []),
        ...(can.destroy ? [{ key: 'destroy', label: '销毁', danger: true, onSelect: () => setOpened({ kind: 'destroy', item }) }] : []),
      ],
    }
  }

  /** 弹层里的那一份：列表刷新后用新的（暂停、改密码后详情跟着变），不在当前列表里了就用打开时的 */
  const itemIn = (kind: Opened['kind']) => (opened?.kind === kind ? (list.data?.items.find((i) => i.id === opened.item.id) ?? opened.item) : null)
  const detailItem = itemIn('detail')

  const sheets = (
    <>
      <DetailSheet item={detailItem} active={active} onClose={() => setOpened(null)} ops={detailItem && opsOf(detailItem)} />
      <RotateSheet item={itemIn('rotate')} onClose={() => setOpened(null)} />
      <DestroyConfirm item={itemIn('destroy')} onClose={() => setOpened(null)} />
      <RenewSheet
        ids={renewIds}
        onClose={() => setRenewIds(null)}
        onDone={() => {
          setRenewIds(null)
          setSel(NO_SELECTION)
        }}
      />
    </>
  )

  // 一份都没开过：不画搜索与筛选，直接给第一步
  if (total === 0 && !narrowed) {
    return (
      <Empty
        className="mt-4"
        icon={<Icon name="store" />}
        title="还没有开过订阅"
        description="开好后把账号和链接发给客户。"
        action={
          canSell ? (
            <Btn tone="soft" size="sm" onClick={onOpen}>
              开第一份订阅
            </Btn>
          ) : undefined
        }
      />
    )
  }

  return (
    <>
      <div ref={topRef} className="scroll-mt-3" />
      {/* 滚动时吸在顶上，翻得再深也能改筛选 */}
      <div data-slot="reseller-tools" className="sticky top-0 z-[3] has-[[aria-expanded=true]]:z-[60] mt-2 mb-1 flex flex-col gap-2 bg-background py-2 [--h-control-sm:40px]">
        {picked > 0 ? (
          <div className="flex min-h-10 animate-enter items-center gap-2 text-label whitespace-nowrap" role="toolbar" aria-label="选中的订阅">
            <button type="button" className="grid size-10 cursor-pointer place-items-center rounded-lg text-muted-foreground hover:bg-sunken-2 hover:text-foreground" aria-label="取消选择" onClick={() => setSel(NO_SELECTION)}>
              <IconClose size={16} />
            </button>
            <b className="font-semibold">
              已选 <Num>{picked}</Num> 份
            </b>
            {!sel.all && listTotal > picked && (
              <Btn size="sm" tone="text" aria-label={`全选 ${listTotal} 份`} onClick={() => setSel({ all: true, excluded: new Set() })}>
                全选
              </Btn>
            )}
            <span className="ml-auto flex gap-2">
              <Btn size="sm" tone="soft" onClick={() => onExport(exportPicked())}>
                导出
              </Btn>
              {pickedRenew.length > 0 && active && me.enabled && (
                <Btn size="sm" onClick={() => setRenewIds(pickedRenew)}>
                  续费 {pickedRenew.length} 份
                </Btn>
              )}
            </span>
          </div>
        ) : (
          <div className="flex min-h-10 items-center gap-2">
            <form
              className="relative min-w-0 flex-1"
              role="search"
              onSubmit={(e) => {
                e.preventDefault()
                // 手机上收起键盘，让人看到结果
                e.currentTarget.querySelector('input')?.blur()
                searchFor(search.trim())
              }}
            >
              <button type="submit" aria-label="搜索" className="absolute top-0 left-0 grid size-10 cursor-pointer place-items-center text-muted-foreground hover:text-foreground">
                <Icon name="search" size={18} />
              </button>
              <Input
                enterKeyHint="search"
                aria-label="按备注、账号或链接搜索"
                placeholder="备注、账号、链接"
                className={cn('h-10 rounded-xl bg-card pl-10 text-body md:text-label', search !== '' && 'pr-10')}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
              {search !== '' && (
                <button type="button" aria-label="清除搜索" className="absolute top-0 right-0 grid size-10 cursor-pointer place-items-center text-muted-foreground hover:text-foreground" onClick={clearSearch}>
                  <IconClose size={14} />
                </button>
              )}
            </form>
            <Menu
              label="筛选与排序"
              triggerClassName={cn(css.filterBtn, only && css.filterOn)}
              triggerLabel={only ? `筛选与排序，只看「${only.label}」` : undefined}
              trigger={
                <>
                  {only ? (only.short ?? only.label) : '筛选'}
                  <Icon name="updown" size={14} />
                </>
              }
              align="end"
              entries={[
                ...ONLY.map((o) => ({ kind: 'toggle' as const, key: o.key, label: o.label, checked: only === o, onChange: (on: boolean) => change(on ? o.on : { state: '', quick: '' }) })),
                { kind: 'separator', key: 'sep' },
                { kind: 'choice', key: 'sort', label: '排序', options: SORTS, value: filter.sort, onChange: (v) => change({ sort: v as ListSort }) },
                { kind: 'choice', key: 'view', label: '显示', options: VIEWS, value: view, onChange: (v) => setView(v as ListView) },
              ]}
            />
            {listTotal > 0 && (
              <Btn size="sm" tone="soft" onClick={() => onExport({ kind: 'filter', filter: scope })}>
                导出
              </Btn>
            )}
          </div>
        )}
        <div className={cn('overflow-x-auto no-scrollbar', countsOff && '[&_[role=radio]>span+span]:invisible')}>
          <FilterTabs label="状态" value={filter.state} onChange={(state) => change({ state })} items={states} />
        </div>
      </div>

      {list.isError ? (
        <LoadError error={list.error} what="订阅列表" onRetry={() => void list.refetch()} />
      ) : list.isPending ? (
        <SubsListSkeleton view={view} />
      ) : list.data.items.length === 0 ? (
        <Empty
          title="没有符合条件的订阅"
          action={
            <Btn
              tone="soft"
              size="sm"
              onClick={() => {
                setSearch('')
                setQ('')
                change({ state: '', quick: '' })
              }}
            >
              看全部订阅
            </Btn>
          }
        />
      ) : (
        <>
          <SubsList
            view={view}
            items={list.data.items}
            busy={list.isPlaceholderData}
            opsOf={opsOf}
            isPicked={(id) => isPicked(sel, id)}
            onPick={(item) => setSel(togglePick(sel, item.id, canOf(item).renew && me.enabled))}
          />
          <Pager
            total={list.data.total}
            limit={PAGE_SIZE}
            offset={filter.offset}
            onChange={(offset) => {
              go({ ...filter, offset })
              topRef.current?.scrollIntoView({ block: 'start' })
            }}
          />
          {topPast && (
            <Btn tone="soft" size="sm" className={css.toTop} onClick={() => topRef.current?.scrollIntoView({ behavior: 'smooth', block: 'start' })}>
              回到顶部
            </Btn>
          )}
        </>
      )}
      {sheets}
    </>
  )
}
