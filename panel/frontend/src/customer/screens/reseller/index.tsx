import { useEffect, useRef, useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Checkbox, DangerConfirm, Empty, FilterTabs, HoldButton, Input, Menu, Pager, Skeleton, Tabs, Tag, TextArea, useToast, type FilterTabItem, type MenuEntry } from '../../../ui'
import { BigNumber, Btn, Icon, Meta, Num, Rows, Row, Sheet } from '../../kit'
import { useResellerMe, type ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { copyText } from '../common/clients'
import { formatDate } from '../common/traffic'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import {
  PAGE_SIZE,
  useApply,
  useDestroy,
  useDestroyPreview,
  useOpen,
  usePlanChoices,
  useRenew,
  useResellerList,
  useRotate,
  useSetBrand,
  useSetTelegram,
  type ListFilter,
  type ListSort,
  type QuickFilter,
} from './api'
import { ExportSheet, type ExportSource } from './Export'
import { DetailSheet } from './Detail'
import { AccountsBanner, StatsPanel } from './Insights'
import {
  BATCH_MAX,
  BRAND_MAX,
  TG_MAX,
  cardText,
  STATE_TEXT,
  STATE_TONE,
  destroyConsequence,
  discountText,
  isPicked,
  itemActions,
  NO_SELECTION,
  pickedCount,
  togglePick,
  type Selection,
  linkTail,
  parseLinks,
  parseOpen,
  remainText,
  resellerUnitPrice,
  remainTone,
  shortId,
  trafficRatio,
  trafficText,
} from './model'
import type { ResellerItem, ResellerState } from './schemas'
import css from './Reseller.module.css'
import { loadView, saveView, type ListView } from './view-pref'

// 分销中心（#/reseller）：还不是分销商时是申请；是分销商时是总览（余额、折扣、今天能开几份、各状态份数、品牌名）、
// 批量开、按链接续费、名下分销订阅列表（勾选续费、详情弹窗、重置链接、先预估再销毁）。
// 入口只在后台开了分销时显示（外框按 useResellerEntry 过滤）；直接打开地址时按总览接口的状态画。
export default function Reseller() {
  const me = useResellerMe()
  if (me.isError) return <LoadError error={me.error} what="分销中心" onRetry={() => void me.refetch()} />
  if (me.isPending) return <Skeleton height={180} radius="var(--radius-lg)" />
  const d = me.data
  if (d.status === '') return d.enabled ? <Apply me={d} /> : <Empty title="分销暂未开放" description="开放后会在这里提交申请。" />
  return <Center me={d} />
}

// ---------------------------------------------------------------------------
// 申请：最近一条待审时只显示「审核中」；驳回的给原因并可再申请
// ---------------------------------------------------------------------------
function Apply({ me }: { me: ResellerMe }) {
  const toast = useToast()
  const apply = useApply()
  const [contact, setContact] = useState('')
  const [channel, setChannel] = useState('')
  const [volume, setVolume] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const app = me.application

  if (app?.status === 'pending') {
    return (
      <section className={css.card} aria-label="申请进度">
        <Tag tone="neutral">审核中</Tag>
        <h2 className={css.h}>申请已提交</h2>
        <Meta>
          提交于 <b>{formatDate(app.created_at)}</b>
        </Meta>
      </section>
    )
  }

  function submit() {
    if (contact.trim() === '') {
      setErrors({ contact: '联系方式要填 1–100 个字' })
      return
    }
    setErrors({})
    apply.mutate(
      { contact: contact.trim(), channel: channel.trim(), expected_volume: volume.trim() },
      {
        onSuccess: () => toast('申请已提交，等待审核'),
        onError: (e) => {
          const fields = (e as { fields?: Record<string, string> }).fields
          setErrors(fields && Object.keys(fields).length > 0 ? fields : { form: e.message || '提交失败，请稍后重试' })
        },
      },
    )
  }

  return (
    <section className={css.card} aria-label="申请成为分销商">
      <h2 className={css.h}>成为分销商</h2>
      <Meta size="sm" className={css.terms}>
        <b>{discountText(me.discount_bp)}</b> · 每天最多开 {me.daily_limit} 份 · 人工审核
      </Meta>
      {app?.status === 'rejected' && (
        <p className={css.warn} role="status">
          上次没有通过{app.reject_reason ? `：${app.reject_reason}` : ''}
        </p>
      )}
      <div className={css.form}>
        <Input label="联系方式" placeholder="Telegram、微信或邮箱" value={contact} maxLength={100} onChange={(e) => setContact(e.target.value)} error={errors.contact} />
        <TextArea label="在哪里卖（选填）" placeholder="发卡网、群、店铺" rows={3} value={channel} maxLength={500} onChange={(e) => setChannel(e.target.value)} error={errors.channel} />
        <Input label="预计每月卖多少（选填）" value={volume} maxLength={100} onChange={(e) => setVolume(e.target.value)} error={errors.expected_volume} />
      </div>
      {errors.form && (
        <p className={css.error} role="alert">
          {errors.form}
        </p>
      )}
      <Btn tone="hot" full busy={apply.isPending} onClick={submit} className={css.submit}>
        提交申请
      </Btn>
    </section>
  )
}

// ---------------------------------------------------------------------------
// 分销商的中心：顶上一张总览卡（余额、开、续），下面三个标签：订阅（默认，天天用）、统计、设置（品牌名、TG 群）
// ---------------------------------------------------------------------------
type Tab = 'subs' | 'stats' | 'settings'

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

function Center({ me }: { me: ResellerMe }) {
  const active = me.status === 'active'
  const canSell = active && me.enabled
  const [tab, setTab] = useState<Tab>('subs')
  const [sheet, setSheet] = useState<'open' | 'links' | 'brand' | 'tg' | null>(null)
  const [exporting, setExporting] = useState<ExportSource | null>(null)
  const total = me.counts.pending + me.counts.live + me.counts.expired + me.counts.ended

  return (
    <div className={css.page}>
      {!active && (
        <p className={css.warn} role="status">
          分销资格已暂停，只能查看；已卖出的订阅照常能用。
        </p>
      )}
      {active && !me.enabled && (
        <p className={css.warn} role="status">
          分销暂未开放，暂时不能开新订阅和续费。
        </p>
      )}

      <section className={css.over} aria-label="分销总览">
        <div className={css.overMain}>
          <div className={css.lbl}>余额</div>
          <div className={css.balance}>
            <BigNumber size="md" prefix="¥" value={(me.balance / 100).toFixed(2)} />
            <a href="#/wallet" className={css.topup}>
              充值
            </a>
          </div>
          <Meta size="sm" className={css.terms}>
            按 <b>{discountText(me.discount_bp)}</b> 开通 · 每天最多开 {me.daily_limit} 份
          </Meta>
        </div>
        <div className={css.acts}>
          <Btn tone="hot" disabled={!canSell} onClick={() => setSheet('open')}>
            开订阅
          </Btn>
          <Btn tone="soft" disabled={!canSell} onClick={() => setSheet('links')}>
            按链接续费
          </Btn>
        </div>
      </section>

      <Tabs
        className={css.tabs}
        label="分销中心"
        idPrefix="reseller"
        value={tab}
        onChange={setTab}
        items={[
          { value: 'subs', label: '我卖出的订阅' },
          { value: 'stats', label: '统计' },
          { value: 'settings', label: '设置' },
        ]}
      />

      <div role="tabpanel" id={`reseller-${tab}`} aria-labelledby={`reseller-tab-${tab}`}>
        {tab === 'subs' && <SubsTab me={me} total={total} onExport={setExporting} />}
        {tab === 'stats' && <StatsPanel />}
        {tab === 'settings' && (
          <Rows className={css.settings}>
            <Row icon="edit" title="品牌名" sub="客户 App 里显示的订阅名" value={me.brand_name || '用套餐名'} onClick={() => setSheet('brand')} />
            {active ? (
              <Row icon="send" title="TG 群" sub="客户打开订阅链接时可一键加群" value={me.telegram_url ? '已填' : '不显示'} onClick={() => setSheet('tg')} />
            ) : (
              <Row icon="send" title="TG 群" sub="暂停期间不显示，也不能改" value={me.telegram_url ? '已填' : '不显示'} />
            )}
          </Rows>
        )}
      </div>

      <OpenSheet open={sheet === 'open'} onClose={() => setSheet(null)} me={me} onOpened={(ids, sum) => setExporting({ kind: 'batch', ids, total: sum })} />
      <ExportSheet source={exporting} onClose={() => setExporting(null)} />
      <LinksSheet open={sheet === 'links'} onClose={() => setSheet(null)} />
      <BrandSheet open={sheet === 'brand'} onClose={() => setSheet(null)} current={me.brand_name} />
      <TelegramSheet open={sheet === 'tg'} onClose={() => setSheet(null)} current={me.telegram_url} />
    </div>
  )
}

/** 订阅标签：补建账号提示、工具条（状态带份数、搜索、快捷筛选、显示与排序、导出；勾选后换成批量操作）、列表 */
function SubsTab({ me, total, onExport }: { me: ResellerMe; total: number; onExport: (s: ExportSource) => void }) {
  const active = me.status === 'active'
  const [filter, setFilter] = useState<ListFilter>({ state: '', q: '', sort: 'new', quick: '', offset: 0 })
  const [view, setView] = useListView()
  const [search, setSearch] = useState('')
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
  const states: readonly FilterTabItem<ResellerState | ''>[] = [
    { value: '', label: '全部' },
    ...(['live', 'pending', 'expired', 'ended'] as const).map((s) => ({
      value: s,
      label: STATE_TEXT[s],
      count: s === 'expired' && me.counts.expired > 0 ? me.counts.expired : undefined,
    })),
  ]

  return (
    <>
      <AccountsBanner unlinked={me.counts.unlinked} active={active} />
      <div ref={topRef} className={css.toolsAnchor} />
      <div className={css.tools}>
        {picked > 0 ? (
          <div className={css.selBar} role="toolbar" aria-label="选中的订阅">
            <button type="button" className={css.selClose} aria-label="取消选择" onClick={() => setSel(NO_SELECTION)}>
              ✕
            </button>
            <b className={css.selCount}>
              已选 <Num>{picked}</Num> 份
              {sel.all && sel.excluded.size > 0 && <span className={css.selSub}>（排除 {sel.excluded.size}）</span>}
            </b>
            {!sel.all && listTotal > picked && (
              <Btn size="sm" tone="soft" onClick={() => setSel({ all: true, excluded: new Set() })}>
                全选 {listTotal} 份
              </Btn>
            )}
            <span className={css.selActs}>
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
            <div className={css.toolsRow}>
              <div className={css.scrollX}>
                <FilterTabs label="状态" value={filter.state} onChange={(state) => change({ state })} items={states} />
              </div>
              <form
                className={css.search}
                role="search"
                onSubmit={(e) => {
                  e.preventDefault()
                  change({ q: search.trim() })
                }}
              >
                <Input size="sm" aria-label="按备注、账号或链接搜索" placeholder="搜备注、账号或链接" value={search} onChange={(e) => setSearch(e.target.value)} />
              </form>
            </div>
            <div className={css.toolsRow}>
              <div className={`${css.chips} ${css.scrollX}`} role="group" aria-label="快捷筛选">
                {QUICK.map((q) => (
                  <button
                    key={q.value}
                    type="button"
                    className={css.chip}
                    aria-pressed={filter.quick === q.value}
                    title={q.hint}
                    onClick={() => change({ quick: filter.quick === q.value ? '' : q.value })}
                  >
                    {q.label}
                  </button>
                ))}
              </div>
              <div className={css.viewOpts}>
                <Menu
                  label="排序与显示"
                  triggerClassName={css.textMenu}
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
          <ul className={view === 'compact' ? css.compact : css.list}>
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
            <Btn tone="soft" size="sm" className={css.toTop} onClick={() => topRef.current?.scrollIntoView({ behavior: 'smooth', block: 'start' })}>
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
function useItemActions({ item, can, renewable, onRenew }: RowProps, before: () => void = () => {}) {
  const toast = useToast()
  const [rotating, setRotating] = useState(false)
  const [destroying, setDestroying] = useState(false)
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

  /** 常用的三个：复制、续费、详情（给了 detail 才有） */
  const buttons = (detail?: () => void) => (
    <>
      {text !== '' && (
        <button type="button" className={css.textBtn} onClick={() => void copy()} aria-label={`复制「${title}」的账号、密码和链接`}>
          复制
        </button>
      )}
      {canRenew && (
        <button type="button" className={css.textBtn} onClick={renew}>
          续费
        </button>
      )}
      {detail && (
        <button type="button" className={css.textBtn} onClick={detail}>
          详情
        </button>
      )}
    </>
  )
  /** 不常用、会改东西的：重置链接、销毁 */
  const rare: { key: string; label: string; danger?: boolean; onSelect: () => void }[] = [
    ...(can.rotate ? [{ key: 'rotate', label: '重置链接', onSelect: rotate }] : []),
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
    <li className={css.item}>
      <div className={css.itemHead}>
        <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={() => onPick(can.renew && renewable)} />
        <Tag tone={STATE_TONE[item.state]}>{STATE_TEXT[item.state]}</Tag>
        <button type="button" className={css.itemName} title={`${title} · #${shortId(item.id)}`} onClick={() => setDetail(true)}>
          {title}
        </button>
        {rare.length > 0 && (
          <Menu label={`「${title}」的更多操作`} triggerLabel={`「${title}」的更多操作`} triggerClassName={css.itemMore} trigger={<span aria-hidden>⋯</span>} align="end" entries={rare} />
        )}
      </div>
      <div className={item.account_email ? css.email : css.noAccount} title={item.account_email || undefined}>
        {item.account_email || '还没有客户账号'}
      </div>
      <div className={css.facts}>
        <span className={css.factPlan} title={item.plan_name}>
          {item.label ? item.plan_name : ''}
        </span>
        <span className={tone === 'bad' ? css.bad : tone === 'warn' ? css.soon : undefined}>{remainText(item)}</span>
      </div>
      <div className={css.traffic}>
        {ratio !== null && <Meter ratio={ratio} />}
        <span title={trafficText(item)}>{trafficText(item)}</span>
      </div>
      <div className={css.itemActs}>{buttons(() => setDetail(true))}</div>
      <DetailSheet item={detail ? item : null} active={active} onClose={() => setDetail(false)} />
      {sheets}
    </li>
  )
}

function Meter({ ratio }: { ratio: number }) {
  return (
    <div className={css.meter} aria-hidden>
      <span className={ratio >= 0.9 ? css.meterBad : undefined} style={{ width: `${Math.max(2, ratio * 100)}%` }} />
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
    <li className={css.crow}>
      <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={() => onPick(can.renew && renewable)} />
      <button type="button" className={css.rowMain} onClick={() => setDetail(true)} aria-label={`「${title}」的详情`}>
        <span className={css.rowLine}>
          <span className={item.state === 'expired' ? `${css.dot} ${css.dot_expired}` : css.dot} title={STATE_TEXT[item.state]} aria-label={STATE_TEXT[item.state]} />
          <b className={css.rowName}>{title}</b>
          <span className={`${css.rowRemain} ${tone === 'bad' ? css.bad : tone === 'warn' ? css.soon : ''}`}>{remainText(item)}</span>
        </span>
        <span className={css.rowSub}>
          {item.account_email ? <span>{item.account_email}</span> : <span className={css.noAccount}>还没有客户账号</span>}
          <span className={css.rowTraffic}>{trafficText(item)}</span>
        </span>
        {ratio !== null && <Meter ratio={ratio} />}
      </button>
      <Menu
        label={`「${title}」的操作`}
        triggerLabel={`「${title}」的操作`}
        triggerClassName={css.rowMore}
        trigger={<span aria-hidden>⋯</span>}
        align="end"
        entries={[{ key: 'detail', label: '详情', onSelect: () => setDetail(true) }, ...entries]}
      />
      <DetailSheet
        item={detail ? item : null}
        active={active}
        onClose={() => setDetail(false)}
        actions={
          <div className={css.detailActs}>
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

// ---------------------------------------------------------------------------
// 弹层：批量开、按链接续费、续费勾选的、品牌名、重置链接；销毁走长按确认
// ---------------------------------------------------------------------------
function OpenSheet({ open, onClose, me, onOpened }: { open: boolean; onClose: () => void; me: ResellerMe; onOpened: (ids: string[], total: number) => void }) {
  const plans = usePlans()
  const mutation = useOpen()
  const key = useIntentKey()
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('1')
  const [labels, setLabels] = useState('')
  const [errors, setErrors] = useState<{ price?: string; count?: string; labels?: string; form?: string }>({})
  const choices = (plans.data ?? [])
    .filter((p) => p.allow_new_purchase)
    .flatMap((p) => p.prices.map((pr) => ({ plan: p, price: pr })))
  const chosen = choices.find((c) => c.price.id === priceId)
  const parsed = parseOpen(count, labels)
  const unit = chosen ? resellerUnitPrice(chosen.price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!chosen) return setErrors({ price: '先选套餐和时长' })
    if ('error' in parsed) return setErrors(parsed.error)
    setErrors({})
    const body = { plan_id: chosen.plan.id, price_id: chosen.price.id, count: parsed.count, labels: parsed.labels }
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          setCount('1')
          setLabels('')
          close()
          onOpened(r.subscription_ids, r.total)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors({ count: f?.count, labels: f?.labels, price: f?.price_id, form: f && Object.keys(f).length > 0 ? undefined : e.message || '没开成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="开订阅"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            {sum !== null ? `开通，扣 ${formatMoney(sum)}` : '开通'}
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <div role="radiogroup" aria-label="套餐和时长" className={css.choices}>
          {plans.isPending && <Skeleton height={50} />}
          {choices.map(({ plan, price }) => (
            <label key={price.id} className={css.choice}>
              <input type="radio" name="reseller-price" checked={priceId === price.id} onChange={() => setPriceId(price.id)} />
              <span>
                <b>{plan.name}</b> · {periodLabel(price.billing_interval, price.interval_count)}
              </span>
              <span className={css.price}>
                <Num>{formatMoney(resellerUnitPrice(price.unit_amount, me.discount_bp))}</Num>
                {me.discount_bp > 0 && <s>{formatMoney(price.unit_amount)}</s>}
              </span>
            </label>
          ))}
          {errors.price && (
            <p className={css.error} role="alert">
              {errors.price}
            </p>
          )}
        </div>
        <Input label="开几份" inputMode="numeric" hint={`一次最多 ${BATCH_MAX} 份，每天最多 ${me.daily_limit} 份`} value={count} onChange={(e) => setCount(e.target.value)} error={errors.count} />
        <TextArea
          label="备注（选填）"
          hint="每行一个，按顺序对应每一份，最多 16 字"
          rows={4}
          value={labels}
          onChange={(e) => setLabels(e.target.value)}
          error={errors.labels}
        />
        <Meta size="sm">
          余额 <b>{formatMoney(me.balance)}</b> · 客户第一次用时才开始计时
        </Meta>
        {errors.form && (
          <p className={css.error} role="alert">
            {errors.form}
          </p>
        )}
      </div>
    </Sheet>
  )
}

function LinksSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    const parsed = parseLinks(text)
    if ('error' in parsed) return setError(parsed.error)
    setError(null)
    const body = { subscription_ids: [], links: parsed.links, price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setText('')
          close()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setError(f?.links ?? f?.subscription_ids ?? (e.message || '没续成，请稍后再试'))
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="按链接续费"
      size={480}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <TextArea
          label="链接"
          hint="每行一条，最多 500 条，按原来买的时长续；有一条认不出就整批不续、不扣钱"
          rows={6}
          value={text}
          onChange={(e) => setText(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

function RenewSheet({ ids, onClose, onDone }: { ids: string[] | null; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    if (!ids) return
    const body = { subscription_ids: ids, links: [], price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setError(null)
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          setError(e.message || '没续成，请稍后再试')
        },
      },
    )
  }

  return (
    <Sheet
      open={ids !== null}
      onClose={close}
      title={ids && ids.length > 1 ? `续费 ${ids.length} 份` : '续费这一份'}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <p className={css.p}>按原来买的时长续，按你的折扣从余额扣。</p>
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

function BrandSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: string }) {
  const toast = useToast()
  const setBrand = useSetBrand()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValue(current)
      setError(null)
    }
  }

  function submit() {
    setBrand.mutate(value.trim(), {
      onSuccess: () => {
        toast(value.trim() ? '品牌名已保存' : '已改回用套餐名')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.brand_name ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="品牌名"
      dismissible={!setBrand.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setBrand.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="客户 App 里显示的名字"
          hint={`最多 ${BRAND_MAX} 字，留空用套餐名`}
          value={value}
          maxLength={BRAND_MAX}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

function RotateSheet({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const rotate = useRotate()
  const key = useIntentKey()
  const [fresh, setFresh] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  function close() {
    setFresh(null)
    setError(null)
    onClose()
  }

  // 那位客户的所有设备断开、影响他人，确认键长按（design-spec 第 9 节）；失败抛出，按钮退回初始状态
  async function go() {
    if (!item) return
    setError(null)
    try {
      const r = await rotate.mutateAsync({ id: item.id, key: key.keyFor(item.id) })
      key.reset()
      setFresh(r.link)
    } catch (e) {
      if (endsIntent(e)) key.reset()
      setError((e instanceof Error && e.message) || '没重置成，请稍后再试')
      throw e
    }
  }

  async function copy() {
    if (fresh && (await copyText(fresh))) toast('新链接已复制')
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <Sheet
      open={item !== null}
      onClose={close}
      title={fresh ? '已重置链接' : '重置这份的订阅链接？'}
      dismissible={!rotate.isPending}
      actions={
        fresh ? (
          <Btn tone="hot" onClick={() => void copy()}>
            复制新链接
          </Btn>
        ) : (
          <>
            <Btn tone="soft" onClick={close} disabled={rotate.isPending}>
              不重置
            </Btn>
            <HoldButton onConfirm={go} confirmAgainLabel="再点一次确认重置链接" doneLabel="已重置">
              按住重置链接
            </HoldButton>
          </>
        )
      }
    >
      {fresh ? (
        <code className={css.link}>{fresh}</code>
      ) : (
        item && (
          <p className={css.p}>
            「{item.label || item.plan_name}」的旧链接（{linkTail(item.link)}）马上失效，客户要重新添加新链接。到期日、流量和客户账号都不变。
          </p>
        )
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

/** 销毁：打开时先预估按哪种规则退、退多少，再长按确认 */
function DestroyConfirm({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const preview = useDestroyPreview(item?.id ?? null)
  const destroy = useDestroy()
  const key = useIntentKey()
  const consequence = preview.isError
    ? `预估没拿到：${preview.error.message}`
    : preview.data
      ? destroyConsequence(preview.data)
      : '正在预估能退多少…'

  return (
    <DangerConfirm
      open={item !== null}
      onClose={onClose}
      title={`销毁「${item ? item.label || item.plan_name : ''}」`}
      consequence={consequence}
      keeps="已扣的钱按上面的规则退回余额，订单记录照留。"
      risks={preview.data ? [] : undefined}
      confirmLabel="按住销毁"
      confirmAgainLabel="再点一次确认销毁"
      onConfirm={async () => {
        if (!item) return
        try {
          const r = await destroy.mutateAsync({ id: item.id, key: key.keyFor(item.id) })
          key.reset()
          toast(r.refund > 0 ? `已销毁，退回 ${formatMoney(r.refund)} 到余额` : '已销毁')
          onClose()
        } catch (e) {
          if (endsIntent(e)) key.reset()
          throw e
        }
      }}
    />
  )
}

function TelegramSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: string }) {
  const toast = useToast()
  const setTelegram = useSetTelegram()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValue(current)
      setError(null)
    }
  }

  function submit() {
    setTelegram.mutate(value.trim(), {
      onSuccess: () => {
        toast(value.trim() ? 'TG 群链接已保存' : '已清空，客户不再看到加群')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.telegram_url ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="TG 群"
      dismissible={!setTelegram.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setTelegram.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="群链接"
          placeholder="https://t.me/你的群"
          hint="https://t.me/ 开头，留空就不显示"
          inputMode="url"
          value={value}
          maxLength={TG_MAX}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}
