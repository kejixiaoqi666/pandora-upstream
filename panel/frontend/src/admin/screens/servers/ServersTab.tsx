import { useMutation } from '@tanstack/react-query'
import { type MouseEvent, useCallback, useEffect, useMemo, useState } from 'react'
import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { formatRegion } from '../../../core/format'
import { Button, Checkbox, ConfirmModal, Empty, Flag, Menu, Modal, QueryView, SearchField, Segmented, Tag, useToast } from '../../../ui'
import { BulkAction, BulkBar, cx, EmptyArt, PageActions, StatusBanner, StatusDot, useNow } from '../../kit'
import {
  meterEmptyText,
  deleteServerNotice,
  filterServers,
  nodesByServer,
  parseServerFilter,
  SERVER_FILTERS,
  SERVER_COVERAGE_FILTERS,
  type ServerCoverageFilter,
  quickToggle,
  serverMeters,
  serverCoverageCounts,
  serverCoverageMatches,
  serverFilterCounts,
  serverPublicIp,
  serverRowFlag,
  type ServerFilter,
} from './logic'
import { createServerBody, emptyServerForm, validateServerForm } from './server-form'
import {
  pruneUpgradePicks,
  UPGRADE_BATCH_MAX,
  upgradePickFull,
  upgradeUnpickableWhy,
  upgradeConfirmBody,
  upgradeSelectable,
  upgradeTarget,
} from './upgrade'
import { InstallModal } from './InstallModal'
import { ServerProxyRotateModal } from './ServerProxyRotateModal'
import x from '../nodes/infra.module.css'
import serversCss from './ServersTab.module.css'
import { heartbeatLabel } from '../nodes/logic'
import css from '../nodes/nodes.module.css'
import { useFailure, useInvalidateNodes, useNodes, useServers } from '../nodes/queries'
import { serverSchema, type Server } from './schemas'
import { Meters, serverStatusTone, ServerFields } from './ServerDetailPage'
import { useDeleteServer, useIssueServerToken, useSetServerStatus, useUpgradeServers, type InstallSecret } from './server-actions'

/** 状态与覆盖合成一组筛选（12-06）：覆盖项的值带前缀，地址里照旧分 f 与 coverage 两个键 */
type FilterValue = ServerFilter | `c:${Exclude<ServerCoverageFilter, 'all'>}`

/** 搜索框停手多久再写回地址 */
const SEARCH_DEBOUNCE_MS = 300

/** 筛选 / 搜索写回地址，默认项省略查询键 */
const listQueryParams = (f: ServerFilter, q: string, coverage: ServerCoverageFilter = 'all') => ({ f: f === 'all' ? null : f, q: q || null, coverage: coverage === 'all' ? null : coverage })

export function ServersTab() {
  const location = useHashLocation()
  const servers = useServers()
  const nodes = useNodes()
  const now = useNow()
  const [adding, setAdding] = useState(false)
  const [install, setInstall] = useState<InstallSecret | null>(null)
  const [removing, setRemoving] = useState<Server | null>(null)
  // 换代理身份：从哪台服务器的菜单打开（弹窗里还能多选别的）
  const [rotating, setRotating] = useState<string | null>(null)
  const [picked, setPicked] = useState<Set<string>>(new Set())
  // 升级哪些：勾选的（批量栏）或全部能升级的（页顶「一键升级」）
  const [confirmUpgrade, setConfirmUpgrade] = useState<'picked' | 'all' | null>(null)
  const token = useIssueServerToken(setInstall)
  const status = useSetServerStatus()
  const upgrade = useUpgradeServers(() => setPicked(new Set()))
  // 删掉的服务器，它的安装命令也没用了
  const remove = useDeleteServer((gone) => setInstall((cur) => (cur?.serverId === gone.id ? null : cur)))
  const tags = useMemo(() => nodesByServer(nodes.data?.nodes ?? []), [nodes.data])
  const list = useMemo(() => servers.data ?? [], [servers.data])
  const target = useMemo(() => upgradeTarget(list), [list])
  const live = useMemo(() => pruneUpgradePicks(picked, list), [picked, list])
  const picks = useMemo(() => list.filter((s) => live.has(s.id)), [list, live])
  const upgradable = useMemo(() => list.filter(upgradeSelectable), [list])
  const chosen = confirmUpgrade === 'all' ? upgradable.slice(0, UPGRADE_BATCH_MAX) : picks

  // 筛选与搜索都在地址里；搜索框是本地文字，停手再回写（每个键都 replace 地址会让受控输入框跳光标）
  const filter = parseServerFilter(location.query.get('f'))
  const rawCoverage = location.query.get('coverage')
  const coverage: ServerCoverageFilter = SERVER_COVERAGE_FILTERS.some((f) => f.value === rawCoverage) ? (rawCoverage as ServerCoverageFilter) : 'all'
  const coverageCounts = useMemo(() => serverCoverageCounts(list), [list])
  const urlQuery = location.query.get('q') ?? ''
  const [query, setQuery] = useState(urlQuery)
  const [syncedQuery, setSyncedQuery] = useState(urlQuery)
  if (urlQuery !== syncedQuery) {
    // 地址被外部改了（前进后退、从详情页返回）：跟着地址走
    setSyncedQuery(urlQuery)
    setQuery(urlQuery)
  }
  const rows = useMemo(() => filterServers(list, filter, query).filter((s) => serverCoverageMatches(s, coverage)), [list, filter, query, coverage])
  const counts = useMemo(() => serverFilterCounts(list, now), [list, now])
  // 勾选列只在有能升级的服务器时出现，免得名称左边常年空一块
  const pickable = target !== null

  const setParams = useCallback(
    (patch: { f?: ServerFilter; q?: string; coverage?: ServerCoverageFilter }) => {
      // 换了条件，隐藏起来的勾选不能还留着被批量升级
      setPicked(new Set())
      navigate('/servers', { replace: true, query: listQueryParams(patch.f ?? filter, patch.q ?? query, patch.coverage ?? coverage) })
    },
    [filter, query, coverage],
  )
  useEffect(() => {
    if (query === urlQuery) return
    const timer = window.setTimeout(() => setParams({ q: query }), SEARCH_DEBOUNCE_MS)
    return () => window.clearTimeout(timer)
  }, [query, urlQuery, setParams])

  const setPick = (id: string, on: boolean) => {
    setPicked((prev) => {
      const next = new Set(prev)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  }

  return (
    <div className={css.stack}>
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setAdding(true)}>
          添加服务器
        </Button>
      </PageActions>
      {/* 能升级的只在这里说一次（12-06：行里不再逐行挂「可升级」）；没有能升级的就不出现 */}
      {target && upgradable.length > 0 && live.size === 0 && (
        <StatusBanner
          tone="neutral"
          title={`${upgradable.length} 台可升级到 ${target}`}
          body={upgradable.length > UPGRADE_BATCH_MAX ? `一次最多升级 ${UPGRADE_BATCH_MAX} 台，其余的下次再升` : undefined}
          action={{ label: '一键升级', disabled: upgrade.isPending, onClick: () => setConfirmUpgrade('all') }}
        />
      )}
      {target && live.size > 0 ? (
        <BulkBar count={live.size} onClear={() => setPicked(new Set())}>
          <BulkAction busy={upgrade.isPending} onClick={() => setConfirmUpgrade('picked')}>
            升级到 {target}（{live.size} 台）
          </BulkAction>
          {live.size >= UPGRADE_BATCH_MAX && <span>一次最多 {UPGRADE_BATCH_MAX} 台</span>}
        </BulkBar>
      ) : (
        <div className={serversCss.sfilters}>
          <SearchField aria-label="搜索服务器" placeholder="名称、地区、IP 或备注" value={query} width={280} onChange={setQuery} />
          <Segmented<FilterValue>
            label="按状态与升级筛选"
            size="sm"
            value={coverage !== 'all' ? `c:${coverage}` : filter}
            onChange={(v) => (v.startsWith('c:') ? setParams({ f: 'all', coverage: v.slice(2) as ServerCoverageFilter }) : setParams({ f: v as ServerFilter, coverage: 'all' }))}
            options={[
              ...SERVER_FILTERS.map((f) => ({ value: f.value as FilterValue, label: <FilterLabel label={f.label} count={servers.data ? counts[f.value] : 0} /> })),
              // 升级与通道覆盖只列有的项（选中的照留），计数同上
              ...SERVER_COVERAGE_FILTERS.filter((f): f is { value: Exclude<ServerCoverageFilter, 'all'>; label: string } => f.value !== 'all' && (coverageCounts[f.value] > 0 || coverage === f.value)).map((f) => ({
                value: `c:${f.value}` as FilterValue,
                label: <FilterLabel label={f.label} count={coverageCounts[f.value]} />,
              })),
            ]}
          />
        </div>
      )}

      <QueryView
        query={servers}
        rows={4}
        isEmpty={(d) => d.length === 0}
        empty={<Empty bare icon={<EmptyArt module="servers" />} title="还没有服务器" description="添加一台服务器，拿到安装命令后在机器上执行即可接入。" />}
      >
        {() => (
          <div className={cx(serversCss.stbl, pickable && serversCss.withPick)}>
            <div className={`${serversCss.srow} ${serversCss.shead}`} aria-hidden="true">
              {pickable && <span />}
              <span>服务器</span>
              <span>负载</span>
              <span>节点</span>
              <span>心跳</span>
              <span />
            </div>
            {rows.length === 0 ? (
              <Empty bare title="没有匹配的服务器" description="换个筛选条件或搜索词试试。" />
            ) : (
              rows.map((s) => {
                const canPick = target !== null && upgradeSelectable(s)
                return (
                  <ServerRow
                    key={s.id}
                    server={s}
                    nodes={tags.get(s.id) ?? []}
                    now={now}
                    pickable={pickable}
                    picked={live.has(s.id)}
                    pickFull={upgradePickFull(live, s.id)}
                    onPick={canPick ? (on) => setPick(s.id, on) : undefined}
                    busy={(token.isPending && token.variables?.id === s.id) || (status.isPending && status.variables?.server.id === s.id)}
                    onOpen={() => navigate(`/servers/${s.id}`)}
                    onToken={() => token.mutate(s)}
                    onToggle={(t) => status.mutate({ server: s, to: t.to, done: t.done })}
                    onRotate={() => setRotating(s.id)}
                    onRemove={() => setRemoving(s)}
                  />
                )
              })
            )}
          </div>
        )}
      </QueryView>

      {install && <InstallModal secret={install} onClose={() => setInstall(null)} />}
      {rotating && <ServerProxyRotateModal servers={list} initial={rotating} onClose={() => setRotating(null)} />}
      <AddServer
        open={adding}
        onClose={() => setAdding(false)}
        onCreated={(s) => {
          setAdding(false)
          token.mutate(s)
        }}
      />
      <ConfirmModal
        open={removing !== null}
        title={`删除服务器「${removing?.name ?? ''}」？`}
        body={removing ? deleteServerNotice(removing) : ''}
        confirmLabel="删除服务器"
        tone="danger"
        onConfirm={() => {
          if (removing) remove.mutate(removing)
          setRemoving(null)
        }}
        onCancel={() => setRemoving(null)}
      />
      <ConfirmModal
        open={confirmUpgrade !== null && chosen.length > 0 && !!target}
        title={`升级 ${chosen.length} 台服务器到 ${target ?? ''}？`}
        body={target ? upgradeConfirmBody(chosen.length, target) : ''}
        confirmLabel="开始升级"
        // 会重启这些服务器上的全部节点：高风险，后台的危险确认是长按
        tone="danger"
        onConfirm={() => {
          setConfirmUpgrade(null)
          upgrade.mutate(chosen)
        }}
        onCancel={() => setConfirmUpgrade(null)}
      />
    </div>
  )
}

/** 筛选页签的文字 + 计数（正文字体、等宽数字；0 不写） */
function FilterLabel({ label, count }: { label: string; count: number }) {
  return (
    <>
      {label}
      {count > 0 && <span className={serversCss.sfCount}>{count}</span>}
    </>
  )
}

/**
 * 一行一台服务器（12-06 减法）：勾选 / 名称（状态点 + 名称 + 最多一个短标签，下一行旗 + IP）/ 占用 / 节点（一行）/ 心跳 / 操作。
 * agent 版本、控制通道与各条提示的原句不再画在行里：短标签悬停看全文，详情页右栏与横幅里都有；整行点开详情
 */
function ServerRow({
  server: s,
  nodes,
  now,
  pickable,
  picked,
  pickFull,
  onPick,
  busy,
  onOpen,
  onToken,
  onToggle,
  onRotate,
  onRemove,
}: {
  server: Server
  nodes: readonly string[]
  now: Date
  /** 列表有没有勾选列（有能升级的服务器才有） */
  pickable: boolean
  picked: boolean
  /** 已勾满一次的上限，这行没勾的不能再勾 */
  pickFull: boolean
  onPick?: (on: boolean) => void
  busy: boolean
  onOpen: () => void
  onToken: () => void
  onToggle: (t: NonNullable<ReturnType<typeof quickToggle>>) => void
  onRotate: () => void
  onRemove: () => void
}) {
  const toggle = quickToggle(s.status)
  const meters = serverMeters(s)
  const allMetersNull = meters.every((m) => m.percent === null)
  const flag = serverRowFlag(s, now)
  const needsToken = s.status === 'draft' && !s.enrolled
  const canCreateNode = s.status === 'draft' && s.enrolled
  const ip = serverPublicIp(s)
  const regionTip = [formatRegion(s.region_code), s.city?.trim()].filter(Boolean).join(' · ')
  const goNewNode = () => navigate('/nodes/nodes', { query: { new: s.id } })
  // 整行点开详情；点到勾选框、按钮、菜单不跳
  const openRow = (e: MouseEvent<HTMLElement>) => {
    if ((e.target as HTMLElement).closest('button, a, input, label, [role="menu"]')) return
    onOpen()
  }
  return (
    <section className={`${serversCss.srow} ${serversCss.sline} ${picked ? serversCss.spicked : ''} ${s.status === 'retired' ? serversCss.cardRetired : ''}`} aria-label={`服务器 ${s.name}`} onClick={openRow}>
      {pickable && (
        <span className={serversCss.spick}>
          {/* 勾不了的行也留一个灰掉的勾选框（12-06 xiaobai：一列时有时无），悬停说原因 */}
          <Checkbox
            small
            aria-label={`选择 ${s.name} 升级`}
            checked={picked}
            disabled={!onPick || pickFull}
            title={!onPick ? upgradeUnpickableWhy(s) : pickFull ? `一次最多升级 ${UPGRADE_BATCH_MAX} 台，先升完这批` : undefined}
            onChange={(e) => onPick?.(e.target.checked)}
          />
        </span>
      )}

      <div className={serversCss.sname}>
        {/* 名字占剩下的宽度，状态标签固定在这一格的右端（12-06 xiaobai：同一种标记位置不能跟着名字长短走），各行对齐 */}
        <div className="tag-end">
          <button type="button" className={serversCss.snameBtn} aria-label={`${s.name} 详情`} onClick={onOpen}>
            <StatusDot tone={serverStatusTone(s)}>
              <span className={`${css.mono} ${serversCss.snameText}`}>{s.name}</span>
            </StatusDot>
          </button>
          <span>
            {flag && (
              <Tag tone={flag.tone} title={flag.hint || undefined}>
                {flag.label}
              </Tag>
            )}
          </span>
        </div>
        <div className={serversCss.ssub}>
          {s.region_code && (
            <span className={serversCss.sflag} title={regionTip} role="img" aria-label={regionTip}>
              <Flag code={s.region_code} />
            </span>
          )}
          <span className={css.mono}>{ip || '—'}</span>
        </div>
      </div>

      <div className={serversCss.sload}>{allMetersNull ? <span className={css.faint} title={meterEmptyText(s)}>—</span> : <Meters meters={meters} compact />}</div>

      <div className={serversCss.snodes} title={nodes.length > 0 ? nodes.join('\n') : undefined}>
        <span className={x.snodeCount} title="在役 / 容量：已上线在服务的节点数 / 这台最多能挂几个节点（草稿、已停用的也占）">
          {s.serving_node_count} / {s.capacity_nodes}
        </span>
        <span className={serversCss.snodeNames}>{nodes.length > 0 ? nodes.join('、') : '—'}</span>
      </div>

      <div className={serversCss.sbeat} title={s.last_heartbeat_at ?? undefined}>
        {s.enrolled || s.last_heartbeat_at ? heartbeatLabel(s.last_heartbeat_at, now) : '—'}
      </div>

      <div className={serversCss.sact}>
        {needsToken && (
          <Button size="sm" variant="primary" disabled={busy} onClick={onToken}>
            安装令牌
          </Button>
        )}
        {canCreateNode && (
          <Button size="sm" variant="secondary" onClick={goNewNode}>
            新建节点
          </Button>
        )}
        <Menu
          label={`${s.name} 的操作`}
          triggerLabel={`${s.name} 的操作`}
          triggerClassName={x.menuBtn}
          trigger={<span aria-hidden="true">⋯</span>}
          align="end"
          entries={[
            { key: 'detail', label: '打开详情', onSelect: onOpen },
            ...(s.status !== 'retired' && !needsToken ? [{ key: 'token', label: '安装令牌', disabled: busy, onSelect: onToken }] : []),
            ...(canCreateNode ? [] : s.status === 'ready' ? [{ key: 'node', label: '新建节点', onSelect: goNewNode }] : []),
            ...(toggle ? [{ key: 'toggle', label: toggle.label, disabled: busy, onSelect: () => onToggle(toggle) }] : []),
            { key: 'rotate', label: '换代理身份', onSelect: onRotate },
            { kind: 'separator' as const, key: 'sep' },
            { key: 'delete', label: '删除', danger: true, disabled: busy, onSelect: onRemove },
          ]}
        />
      </div>
    </section>
  )
}

/** 添加服务器：只收名称、容量、备注；成功后由调用方签发安装令牌 */
function AddServer({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (s: Server) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const [form, setForm] = useState(emptyServerForm)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const create = useMutation({
    mutationFn: (body: Record<string, unknown>) => api.post('v1/servers', serverSchema, { body }),
    onSuccess: (s) => {
      setForm(emptyServerForm())
      setErrors({})
      toast(`服务器 ${s.name} 已添加为草稿，正在签发安装令牌`)
      void invalidate()
      onCreated(s)
    },
    onError: (error) => fail(error, setErrors),
  })
  const submit = () => {
    const found = validateServerForm(form)
    setErrors(found)
    if (!Object.keys(found).length) create.mutate(createServerBody(form))
  }
  return (
    <Modal
      open={open}
      onClose={onClose}
      size="md"
      title="添加服务器"
      eyebrow="建成草稿，接着签发安装令牌"
      actions={
        <>
          <Button size="dialog" variant="text" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={create.isPending} onClick={submit}>
            添加并签发安装令牌
          </Button>
        </>
      }
    >
      <div className={css.stack}>
        <div className={css.faint}>不用填 IP：机器接入后，地区、IP、系统与规格会自动回填。</div>
        <ServerFields form={form} errors={errors} fields={['name', 'capacity', 'notes']} disabled={create.isPending} onChange={setForm} />
      </div>
    </Modal>
  )
}
