import { ArrowUpDownIcon, PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { navigate, parseHash, useHashLocation } from '../../../core/router'
import { useDebounced } from '../../../core/useDebounced'
import { useApi } from '../../../shell/runtime'
import { BulkAction, BulkBar, EmptyArt, PageActions, useNow } from '../../kit'
import { Button, Checkbox, ConfirmModal, Empty, Menu, FilterTabs, Pager, QueryView, SearchField, useToast } from '../../../ui'
import { activationHint } from './bind'
import {
  batchConfirmBody,
  batchPlan,
  filterNodes,
  moveItem,
  nodeCounts,
  type NodeRowKey,
  orderItems,
  parseNodeFilter,
  rowToggle,
  serverSearchTerm,
  tagOptions,
  type NodeFilter,
} from './logic'
import { FILTERS, SEARCH_DEBOUNCE_MS, listQueryParams, nodeCreatedToast } from './logic'
import { runState } from './runtime'
import { useToggleStandaloneSale } from './StandaloneSale'
import { NodeBatchEdit } from './NodeBatchEdit'
import { NodeCopyDialog } from './NodeCopy'
import { NodeCreateWizard } from './NodeCreateWizard'
import { NodeDeleteConfirm } from './NodeOps'
import css from './nodes.module.css'
import s from './NodesTab.module.css'
import { ChainFold } from './ChainMembers'
import { fetchNodeRow, NODE_PAGE, useChainGroups, useFailure, useIntentKey, useInvalidateNodes, useNodePage, useNodes } from './queries'
import { adminNodeSchema, batchStatusResponse, okUpdated, type NodeRow } from './schemas'
import { NODE_BATCH_EDIT_MAX } from './xb'
import { NodeLine } from './NodeLine'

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
  // 搜索框是本地文字，停手 300 毫秒再回写地址（框里的字由 ui 的 SearchField 自己持有，输入法拼字期间不回报）：每个键都 replace 地址会让受控输入框跳光标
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
  const [batchConfirm, setBatchConfirm] = useState<'active' | 'disabled' | null>(null)

  const list = useNodes()
  const chains = useChainGroups()
  // 链式组的成员落地节点默认折叠进入口节点下面，不再平铺在列表里；「链式落地」开关可以把它们摊开
  const [showLanding, setShowLanding] = useState(false)
  const groupByEntry = useMemo(() => new Map((chains.data ?? []).map((g) => [g.entry_node_id, g])), [chains.data])
  const landingIds = useMemo(() => new Set((chains.data ?? []).flatMap((g) => g.members.flatMap((m) => (m.landing_node_id ? [m.landing_node_id] : [])))), [chains.data])
  const nodeById = useMemo(() => new Map((list.data?.nodes ?? []).map((n) => [n.id, n])), [list.data?.nodes])
  const serverMode = !!list.data && list.data.total > list.data.nodes.length
  const serverQuery = useDebounced(serverSearchTerm(query, list.data?.nodes ?? []), SEARCH_DEBOUNCE_MS)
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
  const [deleteTarget, setDeleteTarget] = useState<NodeRow | null>(null)
  const onRowAction = useCallback(
    (id: string, key: NodeRowKey) => {
      if (key === 'detail') return openNode(id)
      if (key === 'ops') return navigate(`/nodes/nodes/${id}/ops`, { query: Object.fromEntries(parseHash(window.location.hash).query) })
      const node = nodesRef.current.find((n) => n.id === id)
      if (key === 'sale') {
        if (node) void toggleSaleRef.current(node)
        return
      }
      if (key === 'delete') return setDeleteTarget(node ?? null)
      setCopyTarget(node ?? null)
    },
    [openNode, setCopyTarget, setDeleteTarget],
  )

  const moveNode = useCallback((index: number, d: -1 | 1) => setSorting((prev) => (prev ? moveItem(prev, index, d) : prev)), [])

  const allPicked = rows.length > 0 && rows.every((n) => picked.has(n.id))
  const overBatchLimit = pickedRows.length > NODE_BATCH_EDIT_MAX
  const showFooter = serverMode && !source.isLoading && !source.isError && source.data != null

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
          <BulkAction busy={batch.isPending && batch.variables === 'active'} onClick={() => setBatchConfirm('active')}>
            显示
          </BulkAction>
          <BulkAction busy={batch.isPending && batch.variables === 'disabled'} onClick={() => setBatchConfirm('disabled')}>
            隐藏
          </BulkAction>
          <BulkAction onClick={openBatchEdit}>批量修改</BulkAction>
        </BulkBar>
      ) : (
        <div className={s.filters}>
          <SearchField
            aria-label="搜索节点"
            placeholder="名称、地区、服务器或地址"
            value={query}
            disabled={!!sorting}
            width={280}
            onChange={(q) => {
              setQuery(q)
              setOffset(0)
            }}
          />
          <FilterTabs<NodeFilter>
            label="按状态筛选"
            value={filter}
            onChange={(v) => setParams({ f: v })}
            // 只给要处理的「离线」带数（设计规范第 6 节：不放总数）；超过一页走服务端时本地只取到一部分，不显示计数，免得数不对
            items={FILTERS.map((f) => ({ value: f.value, label: f.label, ...(f.value === 'offline' && !serverMode && counts.offline > 0 ? { count: counts.offline } : {}) }))}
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
          {sorting && <span className={s.sortHint}>用户订阅里按这个顺序排</span>}
          <span className={s.sortActions}>
            {filter !== 'retired' && (
              <Button
                icon={sorting ? undefined : ArrowUpDownIcon}
                title={sorting ? undefined : '调整用户订阅里节点的先后顺序'}
                onClick={toggleSort}
                busy={saveOrder.isPending}
                variant={sorting ? 'primary' : 'secondary'}
              >
                {sorting ? '完成排序' : '调整排序'}
              </Button>
            )}
            {sorting && (
              <Button variant="text" onClick={() => setSorting(null)} disabled={saveOrder.isPending}>
                取消
              </Button>
            )}
          </span>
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
          <span className={s.colHideMobile}>权限组</span>
          <span className={`${css.right} ${s.colHideMobile}`}>在线</span>
          <span className={`${css.right} ${s.colHideMobile}`}>24h 流量</span>
          <span className={s.stateCell}>
            <span className={`${s.colHideMobile} ${s.switchHead}`}>显示</span>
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
            {!sorting && page.data && (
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
            )}
          </div>
        )}
      </div>

      <ConfirmModal
        open={batchConfirm !== null}
        tone="danger"
        title={batchConfirm === 'active' ? `显示 ${picked.size} 个节点？` : `隐藏 ${picked.size} 个节点？`}
        body={batchConfirm ? batchConfirmBody(pickedRows, batchConfirm) : ''}
        confirmLabel={batchConfirm === 'active' ? '显示' : '隐藏'}
        onConfirm={async () => {
          if (batchConfirm) await batch.mutateAsync(batchConfirm).catch(() => undefined)
          setBatchConfirm(null)
        }}
        onCancel={() => setBatchConfirm(null)}
      />
      <NodeDeleteConfirm node={deleteTarget} onClose={() => setDeleteTarget(null)} />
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
