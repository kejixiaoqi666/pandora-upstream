import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useCallback, useState } from 'react'
import { formatCount, formatDateTime } from '../../../core/format'
import { href, navigate, useHashLocation, type RouteQuery } from '../../../core/router'
import { Button, Empty, FilterTabs, Menu, Money, Pager, QueryView, SearchField, Select, Table, Tag, Toolbar, Truncate, type TableColumn } from '../../../ui'
import { AccountLink, ActiveFilters, CopyButton, EmptyArt, FilterPopover, PageActions } from '../../kit'
import { ORDERS_PAGE, useOrders, type OrderRow } from './queries'
import { ClientUARulesDialog } from './ClientUARulesDialog'
import { LegacyOrdersList } from './LegacyOrdersList'
import { ManualOrder } from './ManualOrder'
import { OrderRowDialogs, type OrderRowAction } from './OrderActions'
import { OrderPage } from './OrderPage'
import { PurchaseLimitsDialog } from './PurchaseLimitsDialog'
import css from './Orders.module.css'
import {
  canCancel,
  canMarkPaid,
  channelLines,
  DEFAULT_ORDER_SORT,
  filterStatuses,
  filterCreatedBefore,
  isOrderFilter,
  isOrderKindFilter,
  isOrderSourceFilter,
  nextOrderSort,
  ORDER_FILTERS,
  ORDER_KIND_FILTERS,
  ORDER_SOURCE_FILTERS,
  orderPlanText,
  orderSourceName,
  orderSourceText,
  parseOrderSort,
  type OrderFilter,
  type OrderKindFilter,
  type OrderSourceFilter,
  type OrderSort,
} from './logic'
import { orderCycle, orderKindLabel, orderStatusView, orderWhat } from './order-view'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

type OrdersTabKey = 'orders' | 'nodes'

interface ListState {
  /** 「独立节点」页签固定只看节点购买单，类型不进地址 */
  tab: OrdersTabKey
  filter: OrderFilter
  kind: OrderKindFilter
  /** 下单来源；地址参数 so（src 已给「迁移前订单」用了） */
  source: OrderSourceFilter
  sort: OrderSort
  q: string
  offset: number
  userId: string
}

/** 查询串：默认值不写进地址 */
function query(st: ListState, extra: RouteQuery = {}): RouteQuery {
  const sorted = st.sort.key !== DEFAULT_ORDER_SORT.key || st.sort.dir !== DEFAULT_ORDER_SORT.dir
  return {
    s: st.filter === 'all' ? undefined : st.filter,
    k: st.kind === 'all' || st.tab === 'nodes' ? undefined : st.kind,
    so: st.source === 'all' ? undefined : st.source,
    sort: sorted ? st.sort.key : undefined,
    dir: sorted ? st.sort.dir : undefined,
    q: st.q || undefined,
    o: st.offset || undefined,
    user_id: st.userId || undefined,
    ...extra,
  }
}
const filterLabel = (options: readonly (readonly [string, string])[], value: string) => options.find(([v]) => v === value)?.[1] ?? value
const path = (tab: OrdersTabKey, id: string | null) => (id ? `/billing/${tab}/${encodeURIComponent(id)}` : `/billing/${tab}`)

export function OrdersTab({ rest, now, tab }: { rest: string[]; now: Date; tab: OrdersTabKey }) {
  const location = useHashLocation()
  const s = location.query.get('s')
  const k = location.query.get('k')
  const so = location.query.get('so')
  const userParam = (location.query.get('user_id') ?? '').trim()
  const state: ListState = {
    tab,
    filter: isOrderFilter(s) ? s : 'all',
    kind: tab === 'nodes' ? 'node' : isOrderKindFilter(k) ? k : 'all',
    source: isOrderSourceFilter(so) ? so : 'all',
    sort: parseOrderSort(location.query.get('sort'), location.query.get('dir')),
    q: location.query.get('q') ?? '',
    offset: Math.max(0, Number.parseInt(location.query.get('o') ?? '', 10) || 0),
    // 非法 uuid 后端回 400：不带上去，筛选标签也不画
    userId: UUID.test(userParam) ? userParam : '',
  }
  // 详情是整页（外框 DETAIL_ROUTES 登记了 billing:orders）；列表的查询串留在地址上，返回链接带回去
  const selected = rest[0] ?? null
  if (tab === 'orders' && location.query.get('src') === 'legacy') return <LegacyOrdersList back={{}} />

  if (selected) {
    return (
      <OrderPage id={selected} now={now} back={{ href: href(path(tab, null), query(state)), label: tab === 'nodes' ? '独立节点订单' : '订单' }} />
    )
  }

  const newParam = tab === 'orders' ? location.query.get('new') : null
  const manualFor = newParam && UUID.test(newParam) ? newParam : null
  // 从用户详情某一份订阅的「给这份开单」进来：#/billing/orders?new=<用户 id>&sub=<订阅 id>，只用来预选落点
  const subParam = location.query.get('sub')
  const entrySubscription = manualFor && subParam && UUID.test(subParam) ? subParam : null
  const manualOpen = newParam !== null

  return (
    <OrdersList
      state={state}
      now={now}
      manualFor={manualFor}
      entrySubscription={entrySubscription}
      manualOpen={manualOpen}
    />
  )
}

function OrdersList({
  state,
  now,
  manualFor,
  entrySubscription,
  manualOpen,
}: {
  state: ListState
  now: Date
  manualFor: string | null
  entrySubscription: string | null
  manualOpen: boolean
}) {
  const change = useCallback(
    (next: Partial<ListState>) => navigate(path(state.tab, null), { replace: true, query: query({ ...state, ...next }) }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- state 由地址派生，按其原始值比较
    [state.tab, state.filter, state.kind, state.source, state.sort.key, state.sort.dir, state.q, state.offset, state.userId],
  )

  const orders = useOrders({ q: state.q.trim() || undefined, status: filterStatuses(state.filter), kind: state.kind === 'all' ? undefined : state.kind, source: state.source === 'all' ? undefined : state.source, sort: state.sort.key, dir: state.sort.dir, user_id: state.userId || undefined, to: filterCreatedBefore(state.filter, now), offset: state.offset })
  const total = orders.data?.total ?? 0
  const nodesTab = state.tab === 'nodes'
  const [limitsOpen, setLimitsOpen] = useState(false)
  const [uaOpen, setUaOpen] = useState(false)
  // 行末「标记已支付 / 取消」点开的那一张（2026-11-10 后台 UI 第 3 批）
  const [rowAct, setRowAct] = useState<{ id: string; action: OrderRowAction } | null>(null)
  const closeRowAct = useCallback(() => setRowAct(null), [])
  // 标签上的邮箱取当前结果的第一行；翻到空页或还没回来时退回 uuid 前 8 位
  const userLabel = orders.data?.orders[0]?.user_email ?? `用户 #${state.userId.slice(0, 8)}`
  // 「独立节点」页签固定按节点购买单查，类型不算条件
  const active = [
    ...(state.userId ? [{ key: 'user', label: `只看 ${userLabel}`, onClear: () => change({ userId: '', offset: 0 }) }] : []),
    ...(!nodesTab && state.kind !== 'all' ? [{ key: 'kind', label: `类型 ${filterLabel(ORDER_KIND_FILTERS, state.kind)}`, onClear: () => change({ kind: 'all', offset: 0 }) }] : []),
    ...(state.source !== 'all' ? [{ key: 'source', label: `来源 ${filterLabel(ORDER_SOURCE_FILTERS, state.source)}`, onClear: () => change({ source: 'all', offset: 0 }) }] : []),
  ]
  const filtered = state.q !== '' || state.filter !== 'all' || active.length > 0
  const clearFilters = () => change({ userId: '', kind: 'all', source: 'all', offset: 0 })

  return (
    <div className={css.page}>
      {!nodesTab && (
        <PageActions>
          <Menu
            label="更多"
            triggerClassName={css.moreTrigger}
            trigger="更多"
            entries={[
              { key: 'limits', label: '购买限制', onSelect: () => setLimitsOpen(true) },
              { key: 'ua', label: '客户端识别', onSelect: () => setUaOpen(true) },
              { key: 'legacy', label: '迁移前订单', onSelect: () => navigate(path('orders', null), { query: { src: 'legacy' } }) },
            ]}
          />
          <Button
            variant="primary"
            icon={PlusSignIcon}
            onClick={() => navigate(path('orders', null), { query: query(state, { new: state.userId || '1' }) })}
          >
            人工开单
          </Button>
        </PageActions>
      )}
      <Toolbar>
        <SearchField aria-label="搜索订单" placeholder="订单号或用户邮箱" delay={300} value={state.q} onChange={(q) => change({ q, offset: 0 })} />
        <FilterTabs
          label="订单状态"
          items={ORDER_FILTERS.map(([value, label]) => ({ value, label }))}
          value={state.filter}
          onChange={(filter) => change({ filter, offset: 0 })}
        />
        <FilterPopover count={active.length} onClear={clearFilters}>
          {!nodesTab && (
            <Select
              label="订单类型"
              options={ORDER_KIND_FILTERS.map(([value, label]) => ({ value, label }))}
              value={state.kind}
              onChange={(e) => change({ kind: e.target.value as OrderKindFilter, offset: 0 })}
            />
          )}
          <Select
            label="下单来源"
            options={ORDER_SOURCE_FILTERS.map(([value, label]) => ({ value, label }))}
            value={state.source}
            onChange={(e) => change({ source: e.target.value as OrderSourceFilter, offset: 0 })}
          />
        </FilterPopover>
      </Toolbar>
      <ActiveFilters items={active} onClear={clearFilters} />
      <QueryView
        query={orders}
        rows={8}
        isEmpty={(d) => d.orders.length === 0}
        empty={
          <Empty
            bare
            icon={filtered ? undefined : <EmptyArt module="billing" />}
            title={filtered ? '没有符合条件的订单' : nodesTab ? '还没有独立节点订单' : '还没有订单'}
            description={
              filtered
                ? '换个关键词或状态再看看。'
                : nodesTab
                  ? '用户在用户端购买独立节点后，订单会出现在这里。'
                  : '用户在用户端下单，或管理员人工开单后，订单会出现在这里。'
            }
          />
        }
      >
        {(d) => (
          <Table
            label={nodesTab ? '独立节点订单列表' : '订单列表'}
            columns={orderColumns((id, action) => setRowAct({ id, action }), nodesTab ? '节点商品' : '套餐', now)}
            sort={{ key: state.sort.key, dir: state.sort.dir }}
            onSortChange={(key) => change({ sort: nextOrderSort(state.sort, key as OrderSort['key']), offset: 0 })}
            rows={d.orders}
            rowKey={(o) => o.id}
            boxed
            fixedLayout
            onRowClick={(o) => navigate(path(state.tab, o.id), { query: query(state) })}
            footer={
              d.orders.length > 0
                ? (
                    <>
                      <span className={css.footerText}>
                        共 {formatCount(total)} 条
                      </span>
                      <Pager
                        inline
                        total={total}
                        limit={ORDERS_PAGE}
                        offset={state.offset}
                        onChange={(offset) => change({ offset })}
                      />
                    </>
                  )
                : undefined
            }
          />
        )}
      </QueryView>
      {!nodesTab && (
        <ManualOrder
          open={manualOpen}
          userId={manualFor}
          entrySubscriptionId={entrySubscription}
          onClose={(createdId) => navigate(path('orders', createdId ?? null), { replace: createdId === undefined, query: query(state) })}
        />
      )}
      {!nodesTab && <PurchaseLimitsDialog open={limitsOpen} onClose={() => setLimitsOpen(false)} />}
      {!nodesTab && <ClientUARulesDialog open={uaOpen} onClose={() => setUaOpen(false)} />}
      {rowAct && <OrderRowDialogs key={`${rowAct.id}:${rowAct.action}`} id={rowAct.id} action={rowAct.action} onClose={closeRowAct} />}
    </div>
  )
}

// 列宽按「一行一条、不折行」排（2026-11-09 后台 UI 第 1 批）：表用 fixedLayout，定宽列放得下最长的值，
// 用户与套餐两列分剩下的宽度、超出写省略号悬停看全文；「人工」写在类型格，订单号格只放号码与复制。
// 12-06：原来定宽列合计 1058px，比 1280 宽屏幕的内容区（约 984px）还宽，用户、套餐两列被挤成一个字、右侧一列被裁掉。
// 做减法收窄：周期并进套餐格，渠道并成一行、≤1339 宽时收起（详情里有），创建时间去掉年份（悬停看全），订单号省略（复制照样是全号）。
// 「来源」列（12-19，外部 PR #279 重做）只写短名、≤1339 宽与渠道一起收起，悬停看域名或客户端名，详情「来源」一行写全。
// 行末「⋯」（12-06 xiaobai：高风险操作不常驻在行上）：待支付单的「标记已支付」「取消订单」（红字）收进菜单，点了弹长按确认、不进详情
export function orderColumns(onAct: (id: string, action: OrderRowAction) => void, planHeader: string, now: Date): TableColumn<OrderRow>[] {
  return [
    {
      key: 'no',
      header: '订单号',
      width: '180px',
      mono: true,
      render: (o) => (
        <>
          <span className={css.noCell}>
            <Truncate text={o.order_no} middle mono />
            {/* 复制按钮自己拦住点击，不会同时打开详情 */}
            <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
              <CopyButton value={o.order_no} label="复制订单号" />
            </span>
          </span>
          <small className={`${css.mSub} m-only`}>
            {o.user_email} · {orderWhat(o)}
          </small>
        </>
      ),
    },
    {
      key: 'user',
      header: '用户',
      hideOnMobile: true,
      render: (o) => (
        <span className={css.ellipsisBlock} title={o.user_email}>
          <AccountLink email={o.user_email} />
        </span>
      ),
    },
    {
      key: 'kind',
      header: '类型',
      width: '96px',
      hideOnMobile: true,
      render: (o) => (
        <span className={css.oneLine}>
          {orderKindLabel(o.kind) || o.kind}
          {o.manual && <span className={css.muted}>· 人工</span>}
        </span>
      ),
    },
    {
      key: 'plan',
      header: planHeader,
      hideOnMobile: true,
      render: (o) => {
        const cycle = orderCycle(o)
        const text = cycle ? `${orderPlanText(o)} · ${cycle}` : orderPlanText(o)
        return (
          <span className={`${css.ellipsisBlock} ${o.plan_name ? '' : css.muted}`} title={text}>
            {orderPlanText(o)}
            {cycle && <span className={css.muted}> · {cycle}</span>}
          </span>
        )
      },
    },
    {
      key: 'amount',
      header: '金额',
      // 手机上状态标签收在这一格，最长的「超时未支付」要放得下
      width: '108px',
      align: 'right',
      sortable: true,
      render: (o) => (
        <>
          <Money minor={o.total_amount} className={css.oneLine} />
          <small className={`${css.mSub} m-only`}>
            <Tag tone={orderStatusView(o, now).tone}>{orderStatusView(o, now).label}</Tag>
          </small>
        </>
      ),
    },
    {
      key: 'source',
      header: '来源',
      width: '72px',
      hideOnMobile: true,
      hideBelow: 'tight',
      render: (o) => (
        <span className={`${css.ellipsisBlock} ${o.source === '' ? css.muted : ''}`} title={orderSourceText(o)}>
          {orderSourceName(o)}
        </span>
      ),
    },
    {
      key: 'channel',
      header: '渠道',
      width: '128px',
      hideOnMobile: true,
      hideBelow: 'tight',
      render: (o) => {
        const { name, sub } = channelLines(o)
        const text = sub ? `${name} · ${sub}` : name
        return <Truncate text={text} className={css.muted} />
      },
    },
    {
      key: 'status',
      header: '状态',
      width: '108px',
      hideOnMobile: true,
      render: (o) => {
        const v = orderStatusView(o, now)
        return (
          <span className={css.oneLine}>
            <Tag tone={v.tone}>{v.label}</Tag>
          </span>
        )
      },
    },
    {
      key: 'created',
      header: '创建时间',
      width: '104px',
      align: 'right',
      hideOnMobile: true,
      sortable: true,
      render: (o) => {
        const full = formatDateTime(o.created_at)
        return <span className={`${css.oneLine} ${css.small}`} title={full}>{full.slice(5)}</span>
      },
    },
    {
      key: 'acts',
      header: '',
      width: '48px',
      align: 'right',
      hideOnMobile: true,
      render: (o) => {
        const markable = canMarkPaid(o)
        const cancellable = canCancel(o)
        if (!markable && !cancellable) return null
        return (
          // 菜单自己拦住点击，不会同时打开详情
          <span className={css.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
            <Menu
              label={`${o.order_no} 的操作`}
              triggerLabel={`${o.order_no} 的操作`}
              triggerClassName={css.menuTrigger}
              trigger={<span aria-hidden="true">⋯</span>}
              align="end"
              entries={[
                ...(markable ? [{ kind: 'item' as const, key: 'mark_paid', label: '标记已支付', onSelect: () => onAct(o.id, 'mark_paid') }] : []),
                ...(cancellable ? [{ kind: 'item' as const, key: 'cancel', label: '取消订单', danger: true, onSelect: () => onAct(o.id, 'cancel') }] : []),
              ]}
            />
          </span>
        )
      },
    },
  ]
}

