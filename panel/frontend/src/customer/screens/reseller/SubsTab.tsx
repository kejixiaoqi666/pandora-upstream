// 分销中心「订阅」标签：排序与快捷筛选、列表或紧凑行、每份的动作（从 index.tsx 拆出）

import { useEffect, useRef, useState } from 'react'
import { Checkbox, Empty, FilterTabs, Input, Menu, Pager, Skeleton, Tag, useToast, type FilterTabItem, type MenuEntry } from '../../../ui'
import { Btn, Icon, Num } from '../../kit'
import type { ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { PAGE_SIZE, usePauseLink, usePlanChoices, useResellerList, type ListFilter, type ListSort, type QuickFilter } from './queries'
import type { ExportSource } from './Export'
import { DetailSheet } from './Detail'
import { AccountsBanner } from './Insights'
import {
  cardText,
  STATE_TEXT,
  STATE_TONE,
  pauseAction,
  pausedTag,
  isPicked,
  itemActions,
  NO_SELECTION,
  pickedCount,
  togglePick,
  type Selection,
  remainText,
  remainTone,
  shortId,
  trafficRatio,
  trafficText,
} from './logic'
import type { ListState, ResellerItem } from './schemas'
import css from './Reseller.module.css'
import subsCss from './SubsTab.module.css'
import { loadView, saveView, type ListView } from './view-pref'
import { DestroyConfirm, RotateSheet } from './ItemSheets'
import { RenewSheet } from './OpenSheets'

const SORTS: readonly { value: ListSort; label: string }[] = [
  { value: 'new', label: '最近开通' },
  { value: 'expire', label: '快到期' },
  { value: 'traffic', label: '流量多' },
]

const QUICK: readonly { value: Exclude<QuickFilter, ''>; label: string; hint: string }[] = [
  { value: 'soon', label: '3 天内到期', hint: '使用中、3 天内到期的' },
  { value: 'noacct', label: '还没账号', hint: '还没挂上客户账号的' },
  { value: 'shared', label: '疑似分享', hint: '近 7 天超过 5 个不同来源更新过订阅' },
]

/** 卡片 / 紧凑：记在本机（view-pref） */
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

/** 订阅标签：补建账号提示、工具条（状态带份数、搜索、快捷筛选、显示与排序、导出；勾选后换成批量操作）、列表 */
export function SubsTab({ me, total, onExport, initialSearch }: { me: ResellerMe; total: number; onExport: (s: ExportSource) => void; initialSearch: string }) {
  const active = me.status === 'active'
  const [filter, setFilter] = useState<ListFilter>({ state: '', q: initialSearch, sort: 'new', quick: '', offset: 0 })
  const [view, setView] = useListView()
  const [search, setSearch] = useState(initialSearch)
  const [sel, setSel] = useState<Selection>(NO_SELECTION)
  const [renewIds, setRenewIds] = useState<string[] | null>(null)
  const list = useResellerList(filter, true)
  const choices = usePlanChoices(true)
  const oneTime = new Set((choices.data ?? []).filter((c) => c.kind === 'one_time').map((c) => c.id))

  const listTotal = list.data?.total ?? 0
  const picked = pickedCount(sel, listTotal)
  // 续费只对逐份勾的、能续的；全选是给导出用的（一次续最多 200 份，跨页全选容易超）
  const pickedRenew = sel.all ? [] : [...sel.picked].filter(([, ok]) => ok).map(([id]) => id)
  const scope = { state: filter.state, q: filter.q, sort: filter.sort, quick: filter.quick }
  const narrowed = filter.state !== '' || filter.q !== '' || filter.quick !== ''
  const { ref: topRef, past: topPast } = useScrolledPast((list.data?.items.length ?? 0) > 6)
  const change = (next: Partial<ListFilter>) => {
    setFilter({ ...filter, ...next, offset: 0 })
    setSel(NO_SELECTION)
  }
  const exportPicked = (): ExportSource => (sel.all ? { kind: 'all', filter: scope, excluded: [...sel.excluded] } : { kind: 'picked', ids: [...sel.picked.keys()] })
  // 筛列表用 FilterTabs（规范第 6 节）；只给要处理的「已过期」带份数，其余不放总数
  const states: readonly FilterTabItem<ListState | ''>[] = [
    { value: '', label: '全部' },
    ...(['live', 'pending', 'expired', 'ended'] as const).map((s) => ({
      value: s,
      label: STATE_TEXT[s],
      count: s === 'expired' && me.counts.expired > 0 ? me.counts.expired : undefined,
    })),
    { value: 'paused', label: '已暂停' },
  ]

  return (
    <>
      <AccountsBanner unlinked={me.counts.unlinked} active={active} />
      <div ref={topRef} className={subsCss.toolsAnchor} />
      <div className={subsCss.tools}>
        {picked > 0 ? (
          <div className={subsCss.selBar} role="toolbar" aria-label="选中的订阅">
            <button type="button" className={subsCss.selClose} aria-label="取消选择" onClick={() => setSel(NO_SELECTION)}>
              ✕
            </button>
            <b className={subsCss.selCount}>
              已选 <Num>{picked}</Num> 份
              {sel.all && sel.excluded.size > 0 && <span className={subsCss.selSub}>（排除 {sel.excluded.size}）</span>}
            </b>
            {!sel.all && listTotal > picked && (
              <Btn size="sm" tone="soft" onClick={() => setSel({ all: true, excluded: new Set() })}>
                全选 {listTotal} 份
              </Btn>
            )}
            <span className={subsCss.selActs}>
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
          <>
            <div className={subsCss.toolsRow}>
              <div className={subsCss.scrollX}>
                <FilterTabs label="状态" value={filter.state} onChange={(state) => change({ state })} items={states} />
              </div>
              <form
                className={subsCss.search}
                role="search"
                onSubmit={(e) => {
                  e.preventDefault()
                  change({ q: search.trim() })
                }}
              >
                <Input size="sm" aria-label="按备注、账号或链接搜索" placeholder="搜备注、账号或链接" value={search} onChange={(e) => setSearch(e.target.value)} />
              </form>
            </div>
            <div className={subsCss.toolsRow}>
              <div className={`${subsCss.chips} ${subsCss.scrollX}`} role="group" aria-label="快捷筛选">
                {QUICK.map((q) => (
                  <button
                    key={q.value}
                    type="button"
                    className={subsCss.chip}
                    aria-pressed={filter.quick === q.value}
                    title={q.hint}
                    onClick={() => change({ quick: filter.quick === q.value ? '' : q.value })}
                  >
                    {q.label}
                  </button>
                ))}
              </div>
              <div className={subsCss.viewOpts}>
                <Menu
                  label="排序与显示"
                  triggerClassName={subsCss.textMenu}
                  trigger={
                    <>
                      {SORTS.find((s) => s.value === filter.sort)?.label}
                      <Icon name="updown" size={14} />
                    </>
                  }
                  align="end"
                  entries={[
                    { kind: 'choice', key: 'sort', label: '排序', options: SORTS, value: filter.sort, onChange: (v) => change({ sort: v as ListSort }) },
                    {
                      kind: 'choice',
                      key: 'view',
                      label: '显示',
                      options: [
                        { value: 'card', label: '卡片' },
                        { value: 'compact', label: '紧凑' },
                      ],
                      value: view,
                      onChange: (v) => setView(v as ListView),
                    },
                  ]}
                />
                {listTotal > 0 && (
                  <Btn size="sm" tone="soft" onClick={() => onExport({ kind: 'filter', filter: scope })}>
                    {narrowed ? '导出筛选' : '导出'}
                  </Btn>
                )}
              </div>
            </div>
          </>
        )}
      </div>

      {list.isError ? (
        <LoadError error={list.error} what="订阅列表" onRetry={() => void list.refetch()} />
      ) : list.isPending ? (
        <Skeleton height={240} radius="var(--radius-lg)" />
      ) : list.data.items.length === 0 ? (
        <Empty title={total === 0 ? '还没有开过订阅' : '没有符合条件的订阅'} />
      ) : (
        <>
          <ul className={view === 'compact' ? subsCss.compact : subsCss.list}>
            {list.data.items.map((item) => {
              const Row = view === 'compact' ? CompactRow : ItemRow
              return (
                <Row
                  key={item.id}
                  item={item}
                  can={active ? itemActions(item, oneTime) : { renew: false, rotate: false, destroy: false }}
                  renewable={me.enabled}
                  active={active}
                  picked={isPicked(sel, item.id)}
                  onPick={(renewable) => setSel(togglePick(sel, item.id, renewable))}
                  onRenew={() => setRenewIds([item.id])}
                />
              )
            })}
          </ul>
          <Pager
            total={list.data.total}
            limit={PAGE_SIZE}
            offset={filter.offset}
            onChange={(offset) => {
              setFilter({ ...filter, offset })
              topRef.current?.scrollIntoView({ block: 'start' })
            }}
          />
          {topPast && (
            <Btn tone="soft" size="sm" className={subsCss.toTop} onClick={() => topRef.current?.scrollIntoView({ behavior: 'smooth', block: 'start' })}>
              回到顶部
            </Btn>
          )}
        </>
      )}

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
}

// ---------------------------------------------------------------------------
// 列表一格：卡片（状态、名字、客户账号、套餐 · 剩余、流量条，底下「复制 · 续费 · 详情」，重置链接和销毁在「⋯」里）
// 或紧凑行（一行一份，点开是详情弹窗，动作在弹窗底部和「⋯」里）
// ---------------------------------------------------------------------------
interface RowProps {
  item: ResellerItem
  can: { renew: boolean; rotate: boolean; destroy: boolean }
  renewable: boolean
  active: boolean
  picked: boolean
  onPick: (renewable: boolean) => void
  onRenew: () => void
}

/** 一份订阅的动作按钮与它们的弹层；before 在打开续费、重置、销毁之前调用（紧凑行用来先关详情，免得两层弹窗叠着） */
function useItemActions({ item, can, renewable, active, onRenew }: RowProps, before: () => void = () => {}) {
  const toast = useToast()
  const [rotating, setRotating] = useState(false)
  const [destroying, setDestroying] = useState(false)
  const pauseLink = usePauseLink()
  const title = item.label || item.plan_name
  const text = cardText(item)
  const canRenew = can.renew && renewable

  async function copy() {
    if (await copyText(text)) toast(item.account_email && !item.account_password ? '已复制账号和链接（客户已改密）' : '已复制')
    else toast('复制失败，请到详情里手动复制', 'danger')
  }
  const renew = () => {
    before()
    onRenew()
  }
  const rotate = () => {
    before()
    setRotating(true)
  }
  const destroy = () => {
    before()
    setDestroying(true)
  }
  // 暂停 / 恢复订阅链接（12-08）：随时可逆，不再二次确认，结果用提示条说清
  const pausing = active ? pauseAction(item) : null
  const togglePause = () => {
    if (!pausing || pauseLink.isPending) return
    pauseLink.mutate(
      { id: item.id, pause: pausing === 'pause' },
      {
        onSuccess: () => toast(pausing === 'pause' ? '已暂停：客户 App 更新不到节点，到期时间不变' : '已恢复：客户在 App 里更新一次就能用'),
        onError: () => toast(pausing === 'pause' ? '暂停失败，请稍后再试' : '恢复失败，请稍后再试', 'danger'),
      },
    )
  }

  /** 常用的三个：复制、续费、详情（给了 detail 才有） */
  const buttons = (detail?: () => void) => (
    <>
      {text !== '' && (
        <Btn tone="text" size="sm" onClick={() => void copy()} aria-label={`复制「${title}」的账号、密码和链接`}>
          复制
        </Btn>
      )}
      {canRenew && (
        <Btn tone="text" size="sm" onClick={renew}>
          续费
        </Btn>
      )}
      {detail && (
        <Btn tone="text" size="sm" onClick={detail}>
          详情
        </Btn>
      )}
    </>
  )
  /** 不常用、会改东西的：重置链接、销毁 */
  const rare: { key: string; label: string; danger?: boolean; onSelect: () => void }[] = [
    ...(can.rotate ? [{ key: 'rotate', label: '重置链接', onSelect: rotate }] : []),
    ...(pausing ? [{ key: 'pause', label: pausing === 'pause' ? '暂停链接' : '恢复链接', onSelect: togglePause }] : []),
    ...(can.destroy ? [{ key: 'destroy', label: '销毁', danger: true, onSelect: destroy }] : []),
  ]
  // 紧凑行右边「⋯」菜单：全部动作，不用先点开详情
  const entries: MenuEntry[] = [
    ...(text !== '' ? [{ key: 'copy', label: '复制账号、密码和链接', onSelect: () => void copy() }] : []),
    ...(canRenew ? [{ key: 'renew', label: '续费', onSelect: onRenew }] : []),
    ...rare,
  ]
  const sheets = (
    <>
      <RotateSheet item={rotating ? item : null} onClose={() => setRotating(false)} />
      <DestroyConfirm item={destroying ? item : null} onClose={() => setDestroying(false)} />
    </>
  )
  return { buttons, rare, entries, sheets }
}

function ItemRow(props: RowProps) {
  const { item, can, renewable, active, picked, onPick } = props
  const [detail, setDetail] = useState(false)
  const { buttons, rare, sheets } = useItemActions(props)
  const title = item.label || item.plan_name
  const tone = remainTone(item)
  const ratio = trafficRatio(item)

  return (
    <li className={subsCss.item}>
      <div className={subsCss.itemHead}>
        <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={() => onPick(can.renew && renewable)} />
        <Tag tone={STATE_TONE[item.state]}>{STATE_TEXT[item.state]}</Tag>
        {pausedTag(item) && <Tag tone="warn">{pausedTag(item)}</Tag>}
        <button type="button" className={subsCss.itemName} title={`${title} · #${shortId(item.id)}`} onClick={() => setDetail(true)}>
          {title}
        </button>
        {rare.length > 0 && (
          <Menu label={`「${title}」的更多操作`} triggerLabel={`「${title}」的更多操作`} triggerClassName={subsCss.itemMore} trigger={<span aria-hidden>⋯</span>} align="end" entries={rare} />
        )}
      </div>
      <div className={item.account_email ? css.email : subsCss.noAccount} title={item.account_email || undefined}>
        {item.account_email || '还没有客户账号'}
      </div>
      <div className={subsCss.facts}>
        <span className={subsCss.factPlan} title={item.plan_name}>
          {item.label ? item.plan_name : ''}
        </span>
        <span className={tone === 'bad' ? css.bad : tone === 'warn' ? subsCss.soon : undefined}>{remainText(item)}</span>
      </div>
      <div className={subsCss.traffic}>
        {ratio !== null && <Meter ratio={ratio} />}
        <span title={trafficText(item)}>{trafficText(item)}</span>
      </div>
      <div className={subsCss.itemActs}>{buttons(() => setDetail(true))}</div>
      <DetailSheet item={detail ? item : null} active={active} onClose={() => setDetail(false)} />
      {sheets}
    </li>
  )
}

function Meter({ ratio }: { ratio: number }) {
  return (
    <div className={subsCss.meter} aria-hidden>
      <span className={ratio >= 0.9 ? subsCss.meterBad : undefined} style={{ width: `${Math.max(2, ratio * 100)}%` }} />
    </div>
  )
}

function CompactRow(props: RowProps) {
  const { item, can, renewable, active, picked, onPick } = props
  const [detail, setDetail] = useState(false)
  const { buttons, rare, entries, sheets } = useItemActions(props, () => setDetail(false))
  const title = item.label || item.plan_name
  const tone = remainTone(item)
  const ratio = trafficRatio(item)

  return (
    <li className={subsCss.crow}>
      <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={() => onPick(can.renew && renewable)} />
      <button type="button" className={subsCss.rowMain} onClick={() => setDetail(true)} aria-label={`「${title}」的详情`}>
        <span className={subsCss.rowLine}>
          <span className={item.state === 'expired' ? `${subsCss.dot} ${subsCss.dot_expired}` : subsCss.dot} title={STATE_TEXT[item.state]} aria-label={STATE_TEXT[item.state]} />
          <b className={subsCss.rowName}>{title}</b>
          {pausedTag(item) && <Tag tone="warn">{pausedTag(item)}</Tag>}
          <span className={`${css.rowRemain} ${tone === 'bad' ? css.bad : tone === 'warn' ? subsCss.soon : ''}`}>{remainText(item)}</span>
        </span>
        <span className={subsCss.rowSub}>
          {item.account_email ? <span>{item.account_email}</span> : <span className={subsCss.noAccount}>还没有客户账号</span>}
          <span className={subsCss.rowTraffic}>{trafficText(item)}</span>
        </span>
        {ratio !== null && <Meter ratio={ratio} />}
      </button>
      <Menu
        label={`「${title}」的操作`}
        triggerLabel={`「${title}」的操作`}
        triggerClassName={subsCss.rowMore}
        trigger={<span aria-hidden>⋯</span>}
        align="end"
        entries={[{ key: 'detail', label: '详情', onSelect: () => setDetail(true) }, ...entries]}
      />
      <DetailSheet
        item={detail ? item : null}
        active={active}
        onClose={() => setDetail(false)}
        actions={
          <div className={subsCss.detailActs}>
            {buttons()}
            {rare.map((e) => (
              <button key={e.key} type="button" className={`${css.textBtn} ${e.danger ? css.danger : ''}`} onClick={e.onSelect}>
                {e.label}
              </button>
            ))}
          </div>
        }
      />
      {sheets}
    </li>
  )
}
