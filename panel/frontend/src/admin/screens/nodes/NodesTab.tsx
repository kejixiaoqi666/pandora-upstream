import { ArrowUpDownIcon, PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { Fragment, memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { formatBytes } from '../../../core/format'
import { href, navigate, parseHash, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { BulkAction, BulkBar, EmptyArt, PageActions, useNow } from '../../kit'
import { Button, Checkbox, Empty, Menu, Pager, QueryView, Region, SearchField, Segmented, Switch, Tag, useToast } from '../../../ui'
import {
  activationHint,
  addressLabel,
  batchPlan,
  filterNodes,
  moveItem,
  nodeCounts,
  nodeState,
  nodeRowEntries,
  type NodeRowKey,
  onlineDevicesLabel,
  onlineUsersView,
  orderItems,
  parseNodeFilter,
  protocolLabel,
  rowToggle,
  sameNodeLine,
  tagOptions,
  type NodeFilter,
  type NodeLineData,
} from './logic'
import { diagnose, type Diagnosis } from './diagnose'
import { nodeCreatedToast } from './infra'
import { runState, certBadge, sameRunState, type RunState } from './runtime'
import { useToggleStandaloneSale } from './StandaloneSale'
import { NodeBatchEdit } from './NodeBatchEdit'
import { NodeCopyDialog } from './NodeCopy'
import { NodeCreateWizard } from './NodeForm'
import css from './nodes.module.css'
import s from './NodesTab.module.css'
import { ChainFold } from './ChainMembers'
import { fetchNodeRow, NODE_PAGE, useChainGroups, useFailure, useIntentKey, useInvalidateNodes, useNodePage, useNodes } from './queries'
import { adminNodeSchema, batchStatusResponse, okUpdated, type NodeRow } from './schemas'
import { NODE_BATCH_EDIT_MAX, trafficPercent, trafficUsageLabel } from './xb'

const FILTERS: ReadonlyArray<{ value: NodeFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'online', label: '在线' },
  { value: 'offline', label: '离线' },
  { value: 'disabled', label: '已隐藏' },
  { value: 'retired', label: '已下线' },
]

/** 服务端搜索的防抖：节点超过一页、搜索交给服务端时，停手 300 毫秒再发请求 */
const SEARCH_DEBOUNCE_MS = 300

function useDebounced<T>(value: T, ms: number): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = window.setTimeout(() => setSettled(value), ms)
    return () => window.clearTimeout(timer)
  }, [value, ms])
  return settled
}

/** 筛选 / 搜索 / 标签写回地址，默认项省略查询键 */
function listQueryParams(f: NodeFilter, q: string, tag: string) {
  return {
    f: f === 'all' ? null : f,
    q: q || null,
    tag: tag || null,
  }
}

/** 打开详情时记下列表所在页，退回时接着看（同一个地址才认） */
let pageBack: { search: string; offset: number } | null = null

export function NodesTab() {
  const location = useHashLocation()
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const batchIntent = useIntentKey()
  // 证书剩余天数按分钟走，不在渲染里读时钟
  const nowDate = useNow()
  const now = nowDate.getTime()

  const filter = parseNodeFilter(location.query.get('f'))
  const preselect = location.query.get('new')
  const urlQuery = location.query.get('q') ?? ''
  const tag = location.query.get('tag') ?? ''
  // 搜索框是本地文字，停手 300 毫秒再回写地址（照工单页的 SearchBox）：每个键都 replace 地址会让受控输入框跳光标
  const [query, setQuery] = useState(urlQuery)
  const [syncedQuery, setSyncedQuery] = useState(urlQuery)
  if (urlQuery !== syncedQuery) {
    // 地址被外部改了（前进后退、从详情页返回）：跟着地址走
    setSyncedQuery(urlQuery)
    setQuery(urlQuery)
  }

  // 从详情退回时接着原来那一页（服务端分页才有）；只认同一组筛选，用过即清
  const [offset, setOffset] = useState(() => {
    const back = pageBack
    pageBack = null
    return back && back.search === window.location.hash ? back.offset : 0
  })
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [sorting, setSorting] = useState<NodeRow[] | null>(null)
  const [creating, setCreating] = useState(false)
  const [createKey, setCreateKey] = useState(0)
  const [batchEditing, setBatchEditing] = useState(false)

  const list = useNodes()
  const chains = useChainGroups()
  // 链式组的成员落地节点默认折叠进入口节点下面，不再平铺在列表里；「链式落地」开关可以把它们摊开
  const [showLanding, setShowLanding] = useState(false)
  const groupByEntry = useMemo(() => new Map((chains.data ?? []).map((g) => [g.entry_node_id, g])), [chains.data])
  const landingIds = useMemo(() => new Set((chains.data ?? []).flatMap((g) => g.members.map((m) => m.landing_node_id))), [chains.data])
  const nodeById = useMemo(() => new Map((list.data?.nodes ?? []).map((n) => [n.id, n])), [list.data?.nodes])
  const serverMode = !!list.data && list.data.total > list.data.nodes.length
  const serverQuery = useDebounced(query.trim(), SEARCH_DEBOUNCE_MS)
  const page = useNodePage({ state: filter, q: serverQuery, tag, offset }, serverMode)
  const source = serverMode ? page : list
  const loaded = source.data?.nodes

  const rows = useMemo(() => {
    if (sorting) return sorting
    const all = serverMode ? (loaded ?? []) : list.data ? filterNodes(list.data.nodes, filter, query, tag, now) : []
    return showLanding || landingIds.size === 0 ? all : all.filter((n) => !landingIds.has(n.id))
  }, [sorting, serverMode, loaded, list.data, filter, query, tag, now, showLanding, landingIds])
  const pickedRows = (loaded ?? []).filter((n) => picked.has(n.id))
  const allTags = useMemo(() => tagOptions(list.data?.nodes ?? []), [list.data?.nodes])
  const counts = useMemo(() => nodeCounts((list.data?.nodes ?? []).filter((n) => showLanding || !landingIds.has(n.id))), [list.data?.nodes, showLanding, landingIds])

  const setParams = useCallback(
    (patch: { f?: NodeFilter; q?: string; tag?: string }) => {
      const nextF = patch.f ?? filter
      const nextQ = patch.q ?? query
      const nextTag = patch.tag ?? tag
      if (patch.f !== undefined || patch.tag !== undefined) setPicked(new Set())
      setOffset(0)
      navigate('/nodes/nodes', { replace: true, query: listQueryParams(nextF, nextQ, nextTag) })
    },
    [filter, query, tag],
  )

  useEffect(() => {
    if (query === urlQuery) return
    const timer = window.setTimeout(() => setParams({ q: query }), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [query, urlQuery, setParams])

  const batch = useMutation({
    mutationFn: (to: 'active' | 'disabled') => {
      const plan = batchPlan(pickedRows, to)
      if (!plan.items.length) return Promise.resolve({ skipped: plan.skipped, updated: 0, to })
      const body = { items: plan.items, serving_status: to }
      return api
        .post('v1/nodes/status:batch', batchStatusResponse, { body, idempotencyKey: batchIntent.keyFor(body) })
        .then((r) => ({ skipped: plan.skipped, updated: r.updated, to }))
    },
    onSuccess: ({ skipped, updated, to }) => {
      batchIntent.reset()
      setPicked(new Set())
      void invalidate()
      const verb = to === 'active' ? '显示' : '隐藏'
      toast(
        updated ? `已${verb} ${updated} 个节点${skipped ? `，跳过 ${skipped} 个（当前状态不能${verb}${to === 'active' ? '或没绑服务器' : ''}）` : ''}` : `选中的节点当前状态都不能${verb}`,
        updated ? 'ok' : 'danger',
      )
    },
    onError: (e) => {
      fail(e, { intent: batchIntent })
      void invalidate()
    },
  })

  // 行内显隐开关：显示走 activate（草稿、已隐藏都能上），隐藏走批量接口的单条；成功后列表刷新，失败回原样
  const toggleIntent = useIntentKey()
  const [togglingId, setTogglingId] = useState<string | null>(null)
  const nodesRef = useRef<NodeRow[]>([])
  const toggleSale = useToggleStandaloneSale()
  const toggleSaleRef = useRef(toggleSale)
  useEffect(() => {
    nodesRef.current = loaded ?? list.data?.nodes ?? []
    toggleSaleRef.current = toggleSale
  }, [loaded, list.data?.nodes, toggleSale])
  // 撤销：Toast 里点「撤销」把这个节点再切回去（2026-11-10 第 3 批）；撤销时直接向服务端取这一行的 row_version（不等列表重取），别人同时改过就按 409 提示
  const undoToggleRef = useRef<(id: string, to: 'active' | 'disabled') => void>(() => {})
  const toggle = useMutation({
    // 打开走上线（草稿、隐藏都能上，服务器随之就绪），关上走停用
    mutationFn: ({ row, to }: { row: NodeRow; to: 'active' | 'disabled' }) => {
      const done = { id: row.id, name: row.name, to, warnings: [] as string[] }
      if (to === 'active') {
        const body = { row_version: row.row_version }
        return api
          .post(`v1/nodes/${row.id}/activate`, adminNodeSchema, { body, idempotencyKey: toggleIntent.keyFor([row.id, body]) })
          .then((r) => ({ ...done, warnings: r.warnings ?? [] }))
      }
      const body = { items: [{ id: row.id, row_version: row.row_version }], serving_status: to }
      return api.post('v1/nodes/status:batch', batchStatusResponse, { body, idempotencyKey: toggleIntent.keyFor(body) }).then(() => done)
    },
    onMutate: ({ row }) => setTogglingId(row.id),
    onSuccess: ({ id, name, to, warnings }) => {
      toggleIntent.reset()
      warnings.forEach((w) => toast(activationHint(w)))
      toast(to === 'active' ? `已显示 ${name}，用户更新订阅后就能用到` : `已隐藏 ${name}，不再下发给用户`, undefined, {
        action: { label: '撤销', onClick: () => undoToggleRef.current(id, to === 'active' ? 'disabled' : 'active') },
      })
    },
    onError: (e) => fail(e, { intent: toggleIntent }),
    onSettled: () => {
      setTogglingId(null)
      void invalidate()
    },
  })
  const onToggle = useCallback(
    (id: string) => {
      const row = nodesRef.current.find((n) => n.id === id)
      const t = row ? rowToggle(row) : null
      if (!row || !t || t.reason) return
      toggle.mutate({ row, to: t.on ? 'disabled' : 'active' })
    },
    [toggle],
  )
  useEffect(() => {
    undoToggleRef.current = (id, to) => {
      // 直接向服务端取这一行：列表可能还没重取完，旧 row_version 会撞 409（真站 11-29 详情页撞过）
      void fetchNodeRow(api, id).then(
        (row) => {
          if (row) toggle.mutate({ row, to })
        },
        (e: unknown) => fail(e),
      )
    }
  }, [api, fail, toggle])

  const saveOrder = useMutation({
    mutationFn: (items: ReturnType<typeof orderItems>) => api.put('v1/nodes/order', okUpdated, { body: { items } }),
    onSuccess: () => {
      setSorting(null)
      void invalidate()
      toast('排序已保存，客户端下次拉取订阅生效')
    },
    onError: (e) => {
      fail(e)
      setSorting(null)
      void invalidate()
    },
  })

  const toggleSort = () => {
    if (!sorting) return setSorting(loaded ? loaded.filter((n) => n.serving_status !== 'retired') : null)
    const items = orderItems(sorting)
    if (!items.length) return setSorting(null)
    if (items.length > 200) return toast('一次最多调整 200 个节点的顺序，请分批', 'danger')
    saveOrder.mutate(items)
  }

  const togglePick = useCallback((id: string, on: boolean) => {
    setPicked((prev) => {
      const next = new Set(prev)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  }, [])

  const openNode = useCallback(
    (id: string) => {
      pageBack = { search: window.location.hash, offset }
      navigate(`/nodes/nodes/${id}`, { query: Object.fromEntries(parseHash(window.location.hash).query) })
    },
    [offset],
  )

  const [copyTarget, setCopyTarget] = useState<NodeRow | null>(null)
  const onRowAction = useCallback(
    (id: string, key: NodeRowKey) => {
      if (key === 'detail') return openNode(id)
      if (key === 'ops') return navigate(`/nodes/nodes/${id}/ops`, { query: Object.fromEntries(parseHash(window.location.hash).query) })
      const node = nodesRef.current.find((n) => n.id === id)
      if (key === 'sale') {
        if (node) void toggleSaleRef.current(node)
        return
      }
      setCopyTarget(node ?? null)
    },
    [openNode],
  )

  const moveNode = useCallback((index: number, d: -1 | 1) => setSorting((prev) => (prev ? moveItem(prev, index, d) : prev)), [])

  const allPicked = rows.length > 0 && rows.every((n) => picked.has(n.id))
  const overBatchLimit = pickedRows.length > NODE_BATCH_EDIT_MAX
  const showFooter = !source.isLoading && !source.isError && source.data != null

  const openBatchEdit = () => {
    if (overBatchLimit) {
      toast('一次最多修改 100 个节点', 'danger')
      return
    }
    setBatchEditing(true)
  }

  return (
    <div className={css.stack}>
      <PageActions>
        <Button
          variant="primary"
          icon={PlusSignIcon}
          disabled={!!sorting}
          onClick={() => {
            setCreateKey((k) => k + 1)
            setCreating(true)
          }}
        >
          新建节点
        </Button>
      </PageActions>

      {picked.size > 0 && !sorting ? (
        <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
          <BulkAction busy={batch.isPending && batch.variables === 'active'} onClick={() => batch.mutate('active')}>
            显示
          </BulkAction>
          <BulkAction busy={batch.isPending && batch.variables === 'disabled'} onClick={() => batch.mutate('disabled')}>
            隐藏
          </BulkAction>
          <BulkAction onClick={openBatchEdit}>批量修改</BulkAction>
        </BulkBar>
      ) : (
        <div className={s.filters}>
          <SearchField
            aria-label="搜索节点"
            placeholder="节点名、地区、服务器或协议"
            value={query}
            disabled={!!sorting}
            width={280}
            onChange={(e) => {
              setQuery(e.target.value)
              setOffset(0)
            }}
          />
          <Segmented<NodeFilter>
            label="按状态筛选"
            size="sm"
            value={filter}
            onChange={(v) => setParams({ f: v })}
            options={FILTERS.map((f) => ({ ...f }))}
            className={sorting ? s.dimmed : undefined}
          />
          {filter === 'cert' && (
            <button
              type="button"
              className={`${s.chipf} ${s.chipfSet}`}
              aria-label="清除「证书异常」筛选"
              onClick={() => setParams({ f: 'all' })}
            >
              证书异常 <span aria-hidden="true">×</span>
            </button>
          )}
          {allTags.length > 0 && (
            <Menu
              label="按标签筛选"
              trigger={tag ? <>标签 · <b>{tag}</b></> : <>＋ 标签</>}
              triggerLabel={tag ? `按标签筛选，当前 ${tag}` : '按标签筛选'}
              triggerClassName={tag ? `${s.chipf} ${s.chipfSet}` : s.chipf}
              entries={[
                { key: '', label: '全部标签', current: !tag, onSelect: () => setParams({ tag: '' }) },
                ...allTags.map((t) => ({
                  key: t,
                  label: t,
                  current: t === tag,
                  onSelect: () => setParams({ tag: t }),
                })),
              ]}
            />
          )}
          {landingIds.size > 0 && (
            <button
              type="button"
              className={showLanding ? `${s.chipf} ${s.chipfSet}` : s.chipf}
              aria-pressed={showLanding}
              title="链式组的落地节点默认折叠在入口节点下面；点这里把它们也平铺出来"
              onClick={() => setShowLanding((v) => !v)}
            >
              {showLanding ? '链式落地节点：已展开' : `链式落地节点：已折叠 ${landingIds.size}`}
            </button>
          )}
          <span className={s.spacer} />
          {filter !== 'retired' && (
            <Button size="sm" icon={sorting ? undefined : ArrowUpDownIcon} className={s.hideNarrow} onClick={toggleSort} busy={saveOrder.isPending} variant={sorting ? 'primary' : 'secondary'}>
              {sorting ? '完成排序' : '调整排序'}
            </Button>
          )}
          {sorting && (
            <Button size="sm" variant="ghost" onClick={() => setSorting(null)} disabled={saveOrder.isPending}>
              取消
            </Button>
          )}
        </div>
      )}

      <div className={s.box}>
        <div className={`${s.grid} ${s.head}`}>
          <span>
            {!sorting && (
              <Checkbox
                small
                aria-label="全选当前列表"
                checked={allPicked}
                indeterminate={!allPicked && rows.some((n) => picked.has(n.id))}
                onChange={(e) => setPicked(e.target.checked ? new Set(rows.map((n) => n.id)) : new Set())}
              />
            )}
          </span>
          <span>节点</span>
          <span className={s.colHideMobile}>服务器</span>
          <span className={s.colHideMobile}>权限组</span>
          <span className={`${css.right} ${s.colHideMobile}`}>在线</span>
          <span className={`${css.right} ${s.colHideMobile}`}>24h 流量</span>
          <span className={s.colHideMobile}>诊断</span>
          <span className={s.stateCell}>
            <span className={s.colHideMobile}>显示</span>
            <span>状态</span>
            <span className={s.colHideMobile} />
          </span>
        </div>
        <QueryView
          query={source}
          rows={6}
          isEmpty={() => rows.length === 0}
          empty={
            filter === 'cert' ? (
              <Empty bare title="没有证书要处理的节点" description="在役节点的证书都正常。" />
            ) : list.data?.nodes.some((n) => n.serving_status !== 'retired') || filter === 'retired' ? (
              <Empty bare title="没有匹配的节点" description="换个筛选条件或搜索词试试。" />
            ) : (
              <Empty bare icon={<EmptyArt module="nodes" />} title="还没有节点" description="新建节点，选好已接入的服务器保存，就开始服务用户。" />
            )
          }
        >
          {() =>
            rows.map((n, i) => (
              <Fragment key={n.id}>
                <NodeLine
                  node={n}
                  run={runState(n)}
                  now={now}
                  index={i}
                  picked={picked.has(n.id)}
                  sorting={!!sorting}
                  onPick={togglePick}
                  onOpen={openNode}
                  onMove={moveNode}
                  onToggle={onToggle}
                  onAction={onRowAction}
                  toggling={togglingId === n.id}
                  first={i === 0}
                  last={i === rows.length - 1}
                  flipUp={rows.length > 6 && i >= rows.length - 3}
                />
                {!sorting && groupByEntry.has(n.id) && <ChainFold group={groupByEntry.get(n.id)!} nodeById={nodeById} />}
              </Fragment>
            ))
          }
        </QueryView>
        {showFooter && (
          <div className={s.tfoot}>
            {serverMode && !sorting && page.data ? (
              <>
                <span>共 {page.data.total} 个匹配 · 筛选与搜索在服务端进行</span>
                <span className={s.spacer} />
                <Pager
                  inline
                  total={page.data.total}
                  limit={NODE_PAGE}
                  offset={offset}
                  onChange={(o) => {
                    setOffset(o)
                    setPicked(new Set())
                  }}
                />
              </>
            ) : (
              <span>共 {counts.total} 个节点 · {counts.online} 个在线</span>
            )}
          </div>
        )}
      </div>

      <NodeBatchEdit rows={pickedRows} open={batchEditing} onClose={() => setBatchEditing(false)} onDone={() => setPicked(new Set())} />
      <NodeCreateWizard
        key={`${createKey}-${preselect ?? ''}`}
        open={creating || !!preselect}
        initialServerId={preselect ?? undefined}
        onClose={() => {
          setCreating(false)
          if (preselect) navigate('/nodes/nodes', { replace: true, query: listQueryParams(filter, query, tag) })
        }}
        onCreated={(saved) => {
          setCreating(false)
          // 照 Xboard：保存后留在列表，新行就在眼前
          const msg = nodeCreatedToast(saved)
          if (msg) toast(msg, 'ok')
          if (preselect) navigate('/nodes/nodes', { replace: true, query: listQueryParams(filter, query, tag) })
        }}
      />
      {copyTarget && <NodeCopyDialog node={copyTarget} open onClose={() => setCopyTarget(null)} />}
    </div>
  )
}

interface NodeLineProps {
  node: NodeLineData
  run: RunState | null
  now: number
  index: number
  picked: boolean
  sorting: boolean
  onPick: (id: string, on: boolean) => void
  onOpen: (id: string) => void
  onMove: (index: number, d: -1 | 1) => void
  onToggle: (id: string) => void
  onAction: (id: string, key: NodeRowKey) => void
  toggling: boolean
  first: boolean
  last: boolean
  /** 靠近列表底部的行，菜单向上弹，免得被表格底边裁掉 */
  flipUp: boolean
}

const NodeLine = memo(function NodeLine({ node: n, run, now, index, picked, sorting, onPick, onOpen, onMove, onToggle, onAction, toggling, first, last, flipUp }: NodeLineProps) {
  const state = nodeState(n)
  const diag = diagnose(n, run, certBadge(n.cert, now))
  const tagList = n.tags
  const visibleTags = tagList.slice(0, 3)
  const extraTagCount = tagList.length - 3
  const allTagsTitle = tagList.join('、')
  const showPeriodTraffic = n.traffic.limit_bytes !== null
  const percent = trafficPercent(n.traffic)
  const isTrafficWarn = percent !== null && percent >= 90
  const online = onlineUsersView(n)
  const devices = onlineDevicesLabel(n)
  const poolNames = n.pools.map((p) => p.name)
  const toggleState = rowToggle(n)
  const mobileSummary = `${protocolLabel(n.node_type)}${state.filter === 'online' ? ` · 在线 ${online.value} 人` : ''}${online.note ? ` · ${online.note}` : ''} · ${formatBytes(n.traffic_bytes_24h)}`

  return (
    <div className={`${s.grid} ${s.line} ${picked ? s.picked : ''} ${n.serving_status === 'retired' ? s.retired : ''}`}>
      <span>{!sorting && <Checkbox small aria-label={`选择 ${n.name}`} checked={picked} onChange={(e) => onPick(n.id, e.target.checked)} />}</span>
      <button type="button" className={s.nameCell} onClick={() => onOpen(n.id)} disabled={sorting}>
        {/* 两行（2026-11-09 后台 UI 第 1 批）：地区 + 名称 + 标签一行，协议 + 地址 + 中转一行。
            地区按显示规范用 ui 的 Region（旗 + HK 香港，城市在悬停里）；名称已以国旗开头时不再画：
            Windows 不画国旗 emoji，会显示成「HK」两个字母，与地区重复 */}
        <div className={s.nameBlock}>
          <div className={s.nameRow}>
            {startsWithFlag(n.name) ? null : <Region code={n.region_code} city={n.city} className={s.region} />}
            <span className={s.nameLine} title={n.name}>{n.name}</span>
            <span className={s.tagsInline}>
              {visibleTags.map((t) => (
                <Tag key={t} tone="neutral">
                  {t}
                </Tag>
              ))}
              {extraTagCount > 0 && (
                <Tag tone="neutral" title={allTagsTitle}>
                  +{extraTagCount}
                </Tag>
              )}
              {n.ech_enabled && <Tag tone="neutral">ECH</Tag>}
              {n.allow_standalone_sale && <Tag tone="info" title="这个节点允许不绑套餐、单独售卖；在「⋯」菜单里关闭">独立售卖</Tag>}
            </span>
          </div>
          <div className={s.addrRow}>
            <span className={s.proto}>{protocolLabel(n.node_type)}</span>
            <span className={s.nsubAddr} title={addressLabel(n)}>{addressLabel(n)}</span>
            {n.relay_count > 0 && <span className={s.relayCount}>+{n.relay_count} 中转</span>}
          </div>
          <div className={s.mobileSummary}>{mobileSummary}</div>
          {diag && <div className={`${s.mobileDiag} ${s[`diag_${diag.tone}`]}`}>{diag.text}</div>}
        </div>
      </button>
      <span className={`${css.muted} ${css.ellipsis} ${s.colHideMobile}`}>{n.server_name ?? '未绑定'}</span>
      <span className={`${s.poolCell} ${s.colHideMobile}`} title={poolNames.join('、')}>
        {poolNames.length === 0 && <span className={css.muted}>—</span>}
        {poolNames.slice(0, 2).map((name) => (
          <Tag key={name} tone="neutral">
            {name}
          </Tag>
        ))}
        {poolNames.length > 2 && <Tag tone="neutral">+{poolNames.length - 2}</Tag>}
      </span>
      <span className={`${css.mono} ${css.right} ${s.onlineCell} ${s.colHideMobile}`} title={online.note ?? devices ?? '窗口内见过的用户数'}>
        <span className={online.value === '—' || online.value === '0' ? s.onlineIdle : s.onlineValue}>{online.value}</span>
        {(online.note ?? devices) && (
          <span className={`${s.trafficLine} ${s.trafficFaint}`}>{online.note ?? devices}</span>
        )}
      </span>
      <span className={`${css.mono} ${css.right} ${s.colHideMobile}`}>
        <span className={s.trafficLine}>{formatBytes(n.traffic_bytes_24h)}</span>
        {showPeriodTraffic && (
          <span className={`${s.trafficLine} ${s.trafficFaint} ${isTrafficWarn ? s.trafficWarn : ''}`} title="本周期用量 / 上限">
            {trafficUsageLabel(n.traffic)}
          </span>
        )}
      </span>
      <span className={`${s.diagCell} ${s.colHideMobile}`}>{diag && <DiagnosisView diag={diag} />}</span>
      <span className={s.stateCell}>
        {sorting ? (
          <>
            <span className={s.switchCell}>
              <Button size="xs" variant="ghost" aria-label={`${n.name} 上移`} disabled={first} onClick={() => onMove(index, -1)}>
                ↑
              </Button>
            </span>
            <span className={s.statusCell}>
              <Button size="xs" variant="ghost" aria-label={`${n.name} 下移`} disabled={last} onClick={() => onMove(index, 1)}>
                ↓
              </Button>
            </span>
            <span />
          </>
        ) : (
          <>
            <span className={s.switchCell}>
              {toggleState && (
                <Switch
                  aria-label={`${toggleState.on ? '隐藏' : '显示'} ${n.name}`}
                  title={toggleState.reason ?? (toggleState.on ? '点一下隐藏（不再下发给用户）' : '点一下显示（下发给用户）')}
                  checked={toggleState.on}
                  disabled={toggling || toggleState.reason !== null}
                  onChange={() => onToggle(n.id)}
                />
              )}
            </span>
            <span className={s.statusCell}>
              <span className={css.state}>
                <span className={`${css.dot} ${css[`dot_${state.tone}`]}`} aria-hidden="true" />
                {state.label}
              </span>
              {state.note && <Tag tone={state.note === '排空中' ? 'warn' : 'neutral'}>{state.note}</Tag>}
            </span>
            <span className={s.menuCell}>
              {/* 「详情」直接露在行末（2026-11-10 第 3 批），菜单里不再重复它 */}
              <button type="button" className={s.rowLink} onClick={() => onOpen(n.id)}>
                详情
              </button>
              <Menu
                label={`${n.name} 的操作`}
                triggerLabel={`${n.name} 的操作`}
                triggerClassName={s.menuTrigger}
                trigger={<span aria-hidden="true">⋯</span>}
                align="end"
                placement={flipUp ? 'top' : 'bottom'}
                entries={nodeRowEntries(n)
                  .filter((e) => e.key !== 'detail')
                  .map((e) => ({ kind: 'item' as const, key: e.key, label: e.label, disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => onAction(n.id, e.key) }))}
              />
            </span>
          </>
        )}
      </span>
    </div>
  )
}, sameLineProps)

/** 名称以国旗 emoji（两个区域指示符）开头 */
function startsWithFlag(name: string): boolean {
  return /^[\u{1F1E6}-\u{1F1FF}]{2}/u.test(name)
}

/** 诊断列：一句话 + 下一步链接；悬停看完整说明 */
function DiagnosisView({ diag }: { diag: Diagnosis }) {
  const { action } = diag
  return (
    <>
      <span className={`${s.diagText} ${s[`diag_${diag.tone}`]}`} title={diag.detail || diag.text}>
        {diag.text}
      </span>
      {action && (
        <a className={s.diagAction} href={href(action.path, action.query)}>
          {action.label} →
        </a>
      )}
    </>
  )
}

function sameLineProps(a: NodeLineProps, b: NodeLineProps): boolean {
  return (
    a.index === b.index &&
    a.now === b.now &&
    a.picked === b.picked &&
    a.sorting === b.sorting &&
    a.first === b.first &&
    a.last === b.last &&
    a.flipUp === b.flipUp &&
    a.onPick === b.onPick &&
    a.onOpen === b.onOpen &&
    a.onMove === b.onMove &&
    a.onToggle === b.onToggle &&
    a.onAction === b.onAction &&
    a.toggling === b.toggling &&
    sameRunState(a.run, b.run) &&
    sameNodeLine(a.node, b.node)
  )
}
