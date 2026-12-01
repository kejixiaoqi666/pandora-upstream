import { useState } from 'react'
import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, FilterTabs, Menu, QueryView, SearchField, Select, Switch, Table, Tag, Toolbar, useToast, type TableColumn } from '../../../ui'
import { EmptyArt, PageActions } from '../../kit'
import { useIntentKey } from '../../actions'
import { planDeletedSchema, planOrderSchema, planResponseSchema, useInvalidatePlans, usePlans, usePoolOptions, type PlanDetail, type PlanKind, type PlanRow } from './api'
import { CreateModal } from './CreateModal'
import { usePlanWrite } from './write'
import { useCatalogFailure } from './failure'
import { canMove, copyForm, flippedSalesBody, lineLabel, movedOrder, pendingNote, priceSummary, rowMenu, switchView, type RowMenuKey, type SwitchKey } from './listActions'
import {
  filterPlans,
  hiddenRetiredCount,
  sortPlans,
  kindCounts,
  KIND_LABELS,
  PLAN_STATUS_VIEW,
  planListView,
  STATUS_FILTER_OPTIONS,
  isKindFilter,
  isStatusFilter,
  type CreateForm,
  type DetailTab,
  type KindFilter,
  type StatusFilter,
} from './model'
import { ProductsTab } from '../nodes/ProductsTab'
import css from './Plans.module.css'

/** 类型筛选之外多一项「独立节点」：列出全部独立节点商品（不挂套餐的只在这里管），地址 /plans?kind=nodes */
export type ListKind = KindFilter | 'nodes'

export const isListKind = (v: string | null): v is ListKind => v === 'nodes' || isKindFilter(v)

export interface ListState {
  kind: ListKind
  status: StatusFilter
  q: string
}

const KIND_TABS: ReadonlyArray<readonly [Exclude<KindFilter, 'all'>, string]> = [
  ['subscription', '订阅'],
  ['one_time', '一次性'],
]

export function PlanList(props: {
  state: ListState
  onChange: (next: Partial<ListState>) => void
  onOpen: (id: string, tab?: DetailTab) => void
}) {
  const { state, onChange, onOpen } = props
  const api = useApi()
  const toast = useToast()
  const fail = useCatalogFailure()
  const { run } = usePlanWrite()
  const intent = useIntentKey()
  const invalidate = useInvalidatePlans()
  const plans = usePlans()
  const pools = usePoolOptions(true)
  const [creating, setCreating] = useState<{ kind: PlanKind; initial: CreateForm | null } | null>(null)
  // 正在写的行（开关、复制取详情）：同一行同时只做一件事
  const [busyId, setBusyId] = useState<string | null>(null)
  // 待确认删除的套餐；没用过的物理删除、用过的转为已删除，由后端判
  const [deleting, setDeleting] = useState<PlanRow | null>(null)
  const counts = plans.data ? kindCounts(plans.data, state.status) : null
  const initialKind: PlanKind = state.kind === 'one_time' ? 'one_time' : 'subscription'
  const poolNames = new Map((pools.data ?? []).map((p) => [p.id, p.name]))
  // 表里看到的顺序与「上移 / 下移」找邻居用同一份，别各算各的
  const planKind: KindFilter = state.kind === 'nodes' ? 'all' : state.kind
  const shown = (rows: readonly PlanRow[]) => sortPlans(filterPlans(rows, { ...state, kind: planKind }))
  const kindTabs = counts && (
    <FilterTabs<ListKind>
      label="按类型筛选"
      value={state.kind}
      onChange={(kind) => onChange({ kind })}
      items={[{ value: 'all', label: '全部', count: counts.all }, ...KIND_TABS.map(([value, label]) => ({ value, label, count: counts[value] })), { value: 'nodes', label: '独立节点' }]}
    />
  )

  if (state.kind === 'nodes') {
    return (
      <div className={css.page}>
        <Toolbar>{kindTabs}</Toolbar>
        <ProductsTab />
      </div>
    )
  }

  const fetchDetail = (id: string): Promise<PlanDetail> =>
    api.get(`v1/plans/${encodeURIComponent(id)}`, planResponseSchema).then((r) => r.plan)

  // 行内开关：取最新详情，翻转那一项，整体写回销售设置（接口是整体替换）
  const flip = async (row: PlanRow, key: SwitchKey) => {
    setBusyId(row.id)
    try {
      const detail = await fetchDetail(row.id)
      const res = await run('put', `v1/plans/${encodeURIComponent(row.id)}/sales`, flippedSalesBody(detail, key))
      if (res) toast(key === 'new' ? (res.allow_new_purchase ? `「${row.name}」已开放新购` : `「${row.name}」已停止新购`) : res.allow_renewal ? `「${row.name}」已开放续费` : `「${row.name}」已停止续费`)
    } catch (e) {
      fail(e)
    } finally {
      setBusyId(null)
    }
  }

  // 上移 / 下移：按筛选后看到的邻居换位，整份顺序写回（接口要求恰好是现有全部套餐）
  const move = async (row: PlanRow, dir: 'up' | 'down', visible: readonly PlanRow[]) => {
    const next = movedOrder((plans.data ?? []).map((p) => p.id), visible.map((p) => p.id), row.id, dir)
    if (!next) return
    setBusyId(row.id)
    try {
      await api.put('v1/plans/order', planOrderSchema, { body: { ids: next }, idempotencyKey: intent.keyFor(['plans/order', next]) })
      intent.reset()
      await invalidate()
      toast(dir === 'up' ? `「${row.name}」已上移` : `「${row.name}」已下移`)
    } catch (e) {
      fail(e, { intent })
      void invalidate()
    } finally {
      setBusyId(null)
    }
  }

  const copy = async (row: PlanRow) => {
    setBusyId(row.id)
    try {
      const detail = await fetchDetail(row.id)
      setCreating({ kind: detail.kind, initial: copyForm(detail) })
    } catch (e) {
      fail(e)
    } finally {
      setBusyId(null)
    }
  }

  const remove = async (row: PlanRow) => {
    try {
      const res = await api.delete(`v1/plans/${encodeURIComponent(row.id)}`, planDeletedSchema, { idempotencyKey: intent.keyFor(['plans/delete', row.id]) })
      intent.reset()
      setDeleting(null)
      await invalidate()
      toast(res.mode === 'soft' ? `已删除「${row.name}」，已买的用户用到到期` : `已删除「${row.name}」`)
    } catch (e) {
      setDeleting(null)
      fail(e, { intent })
    }
  }

  const onMenu = (row: PlanRow, key: RowMenuKey) => {
    switch (key) {
      case 'edit':
        return onOpen(row.id)
      case 'copy':
        return void copy(row)
      case 'delete':
        return setDeleting(row)
    }
  }

  return (
    <div className={css.page}>
      {/* 「新建」进外框页头右侧的操作插槽 */}
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setCreating({ kind: initialKind, initial: null })}>
          新建
        </Button>
      </PageActions>

      <Toolbar
        end={
          <Select
            aria-label="按状态筛选"
            options={STATUS_FILTER_OPTIONS}
            value={state.status}
            onChange={(e) => onChange({ status: isStatusFilter(e.target.value) ? e.target.value : 'inuse' })}
          />
        }
      >
        <SearchField
          aria-label="搜索套餐"
          placeholder="名称或代码"
          value={state.q}
          onChange={(e) => onChange({ q: e.target.value })}
        />
        {kindTabs}
      </Toolbar>

      <QueryView
        query={plans}
        rows={8}
        isEmpty={(rows) => rows.length === 0}
        empty={<Empty bare icon={<EmptyArt module="plans" />} title="还没有套餐" description="点「新建」建第一个套餐" />}
      >
        {(rows) => (
          <>
            <PlanTable
              rows={shown(rows)}
              hasAny={rows.length > 0}
              poolNames={poolNames}
              busyId={busyId}
              onOpen={onOpen}
              onFlip={(row, key) => void flip(row, key)}
              onMenu={onMenu}
              onMove={(row, dir) => void move(row, dir, shown(rows))}
            />
            {hiddenRetiredCount(rows, state.status) > 0 && (
              <button type="button" className={css.hiddenHint} onClick={() => onChange({ status: 'all' })}>
                另有 {hiddenRetiredCount(rows, state.status)} 个停售且没人用的套餐，点这里看全部
              </button>
            )}
          </>
        )}
      </QueryView>

      <ConfirmModal
        open={deleting !== null}
        title={`删除「${deleting?.name ?? ''}」？`}
        body="删除后不能恢复。已经买了的用户照常用到到期，但不能续费。只想暂时不卖，请改用「销售」开关。"
        confirmLabel="删除套餐"
        tone="danger"
        onCancel={() => setDeleting(null)}
        onConfirm={() => (deleting ? remove(deleting) : undefined)}
      />

      {creating && (
        <CreateModal
          open
          initialKind={creating.kind}
          initial={creating.initial}
          onClose={() => setCreating(null)}
          onCreated={(id) => {
            setCreating(null)
            onOpen(id)
          }}
        />
      )}
    </div>
  )
}

function PlanTable({
  rows,
  hasAny,
  poolNames,
  busyId,
  onOpen,
  onFlip,
  onMenu,
  onMove,
}: {
  rows: readonly PlanRow[]
  hasAny: boolean
  poolNames: ReadonlyMap<string, string>
  busyId: string | null
  onOpen: (id: string, tab?: DetailTab) => void
  onFlip: (row: PlanRow, key: SwitchKey) => void
  onMenu: (row: PlanRow, key: RowMenuKey) => void
  onMove: (row: PlanRow, dir: 'up' | 'down') => void
}) {
  const flipCell = (r: PlanRow, key: SwitchKey) => {
    const v = switchView(r, key)
    return (
      // 开关与菜单所在格自己拦住点击与按键，不会顺带进详情
      <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()} title={v.reason ?? undefined}>
        <Switch
          aria-label={`${r.name}${key === 'new' ? '新购' : '续费'}`}
          checked={v.checked}
          disabled={v.disabled || busyId === r.id}
          onChange={() => onFlip(r, key)}
        />
      </span>
    )
  }

  const columns: TableColumn<PlanRow>[] = [
    {
      key: 'name',
      header: '名称',
      render: (r) => {
        const note = pendingNote(r)
        return (
          <span className={css.cellName}>
            <span className={css.nameRow}>
              <span className={css.nameText}>{r.name}</span>
              {r.recommended && <Tag tone="info">推荐</Tag>}
              {note && <Tag tone="warn">{note}</Tag>}
            </span>
            <span className={`${css.subText} ${css.mono}`}>
              {r.code} · {KIND_LABELS[r.kind]}
            </span>
            {/* 手机上价格列收起（固定布局下 200 宽的价格列会把名称挤成 0 宽），主价挪到这里 */}
            <span className={`${css.subText} m-only`}>{priceSummary(r).main}</span>
          </span>
        )
      },
    },
    {
      key: 'price',
      hideOnMobile: true,
      header: '价格',
      width: '200px',
      render: (r) => {
        const p = priceSummary(r)
        return (
          <span className={css.cellName} title={p.all}>
            <span className={css.nowrap}>
              {p.main}
              {p.more && <span className={css.moreText}> · {p.more}</span>}
            </span>
            {p.reset && <span className={css.subText}>{p.reset}</span>}
          </span>
        )
      },
    },
    {
      key: 'quota',
      hideOnMobile: true,
      header: '额度',
      width: '150px',
      render: (r) => {
        const view = planListView(r)
        return (
          <span className={css.cellName}>
            <span className={css.nowrap}>{view.quota}</span>
            {view.quotaSub && <span className={`${css.subText} ${css.nowrap}`}>{view.quotaSub}</span>}
          </span>
        )
      },
    },
    {
      key: 'lines',
      hideOnMobile: true,
      header: '权限组',
      width: '150px',
      render: (r) => {
        const l = lineLabel(r, poolNames)
        return (
          <span className={`${css.ellipsisBlock} ${l.warn ? css.warnText : ''}`} title={l.text}>
            {l.text}
          </span>
        )
      },
    },
    {
      key: 'subs',
      hideOnMobile: true,
      header: '有效订阅',
      width: '84px',
      align: 'right',
      render: (r) => <span className={css.monoText}>{planListView(r).subs}</span>,
    },
    { key: 'new', hideOnMobile: true, header: '新购', width: '64px', render: (r) => flipCell(r, 'new') },
    { key: 'renewal', hideOnMobile: true, header: '续费', width: '64px', render: (r) => flipCell(r, 'renewal') },
    {
      key: 'status',
      header: '状态',
      width: '80px',
      align: 'right',
      render: (r) => {
        const view = PLAN_STATUS_VIEW[r.status]
        return <Tag tone={view.tone}>{view.label}</Tag>
      },
    },
    {
      key: 'actions',
      header: '',
      width: '96px',
      align: 'right',
      render: (r) => (
        <span className={css.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
          {/* 「编辑」直接露在行末（2026-11-10 第 3 批），菜单里不再重复它 */}
          <button type="button" className={css.rowLink} onClick={() => onMenu(r, 'edit')}>
            编辑
          </button>
          <Menu
            label={`${r.name}的操作`}
            triggerLabel={`${r.name}的操作`}
            triggerClassName={css.menuTrigger}
            trigger={<span aria-hidden="true">⋯</span>}
            align="end"
            entries={[
              ...rowMenu()
                .filter((m) => m.key !== 'edit')
                .flatMap((m) => [
                  ...(m.separator ? [{ kind: 'separator' as const, key: `sep-${m.key}` }] : []),
                  { kind: 'item' as const, key: m.key, label: m.label, onSelect: () => onMenu(r, m.key) },
                ]),
              { kind: 'separator' as const, key: 'sep-order' },
              { kind: 'item' as const, key: 'up', label: '上移', disabled: !canMove(rows, r.id, 'up') || busyId !== null, onSelect: () => onMove(r, 'up') },
              { kind: 'item' as const, key: 'down', label: '下移', disabled: !canMove(rows, r.id, 'down') || busyId !== null, onSelect: () => onMove(r, 'down') },
            ]}
          />
        </span>
      ),
    },
  ]

  if (rows.length === 0) {
    return hasAny ? <Empty bare title="没有匹配的套餐" description="换个筛选条件，或点「新建」" /> : null
  }
  return (
    <Table
      label="套餐列表"
      columns={columns}
      rows={rows}
      rowKey={(r) => r.id}
      onRowClick={(r) => onOpen(r.id)}
      boxed
      overflowVisible
      fixedLayout
    />
  )
}
