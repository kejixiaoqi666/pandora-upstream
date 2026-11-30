import { useMutation } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { formatCount } from '../../../core/format'
import { Button, Checkbox, ConfirmModal, Empty, Menu, Modal, QueryView, Region, SearchField, Segmented, StatStrip, Tag, useToast, type StatItem } from '../../../ui'
import { BulkAction, BulkBar, EmptyArt, PageActions, StatusDot, useNow } from '../../kit'
import {
  meterEmptyText,
  createServerBody,
  deleteServerNotice,
  emptyServerForm,
  filterServers,
  lastUpgradeLine,
  nodesByServer,
  parseServerFilter,
  pruneUpgradePicks,
  SERVER_FILTERS,
  SERVER_COVERAGE_FILTERS,
  type ServerCoverageFilter,
  UPGRADE_BATCH_MAX,
  upgradePickFull,
  quickToggle,
  serverStateView,
  serverMeters,
  serverNotes,
  serverNextStep,
  serverCoverageCounts,
  serverCoverageMatches,
  serverTransportCoverage,
  serverStats,
  serverSubtitle,
  upgradeBlockNote,
  upgradeConfirmBody,
  upgradeOffer,
  upgradeSelectable,
  upgradeTarget,
  validateServerForm,
  type ServerFilter,
  type ServerStats,
} from './infra'
import { InstallModal } from './InstallModal'
import x from './infra.module.css'
import { heartbeatLabel } from './logic'
import css from './nodes.module.css'
import { useFailure, useInvalidateNodes, useNodes, useServers } from './queries'
import { serverSchema, type Server } from './schemas'
import { Meters, serverStatusTone, ServerFields } from './ServerDetailPage'
import { useDeleteServer, useIssueServerToken, useSetServerStatus, useUpgradeServers, type InstallSecret } from './serverActions'

function serverStatItems(st: ServerStats): StatItem[] {
  return [
    { label: '服务器总数', value: formatCount(st.total) },
    { label: '在线', value: formatCount(st.online) },
    { label: '离线 / 失联', value: formatCount(st.offline) },
    { label: '高负载', value: formatCount(st.highLoad) },
    { label: '在役节点', value: formatCount(st.servingNodes) },
  ]
}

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
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [confirmUpgrade, setConfirmUpgrade] = useState(false)
  const token = useIssueServerToken(setInstall)
  const status = useSetServerStatus()
  const upgrade = useUpgradeServers(() => setPicked(new Set()))
  // 删掉的服务器，它的安装命令也没用了
  const remove = useDeleteServer((gone) => setInstall((cur) => (cur?.serverId === gone.id ? null : cur)))
  const tags = useMemo(() => nodesByServer(nodes.data?.nodes ?? []), [nodes.data])
  const list = useMemo(() => servers.data ?? [], [servers.data])
  const target = useMemo(() => upgradeTarget(list), [list])
  const live = useMemo(() => pruneUpgradePicks(picked, list), [picked, list])
  const chosen = useMemo(() => list.filter((s) => live.has(s.id)), [list, live])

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
  const retiredCount = useMemo(() => list.filter((s) => s.status === 'retired').length, [list])
  const online = useMemo(() => list.filter((s) => s.status === 'ready' && s.heartbeat_online).length, [list])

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
      <StatStrip label="服务器统计" count={5} items={servers.data ? serverStatItems(serverStats(list)) : undefined} />
      {target && live.size > 0 ? (
        <BulkBar count={live.size} onClear={() => setPicked(new Set())}>
          <BulkAction busy={upgrade.isPending} onClick={() => setConfirmUpgrade(true)}>
            升级到 {target}（{live.size} 台）
          </BulkAction>
          {live.size >= UPGRADE_BATCH_MAX && <span>一次最多 {UPGRADE_BATCH_MAX} 台</span>}
        </BulkBar>
      ) : (
        <div className={x.sfilters}>
          <SearchField aria-label="搜索服务器" placeholder="名称、地区、IP 或备注" value={query} width={280} onChange={(e) => setQuery(e.target.value)} />
          <Segmented<ServerFilter>
            label="按状态筛选"
            size="sm"
            value={filter}
            onChange={(v) => setParams({ f: v })}
            options={SERVER_FILTERS.map((f) => ({ ...f }))}
          />
          {servers.data && (
            <div className={x.sfCoverage}>
              <Segmented<ServerCoverageFilter>
                label="按升级与通道覆盖筛选"
                size="sm"
                value={coverage}
                onChange={(v) => setParams({ coverage: v })}
                options={SERVER_COVERAGE_FILTERS.map((f) => ({ ...f, label: f.value === 'all' ? `全部 ${list.length - retiredCount}` : `${f.label} ${coverageCounts[f.value as Exclude<ServerCoverageFilter, 'all'>]}` }))}
              />
            </div>
          )}
        </div>
      )}

      <QueryView
        query={servers}
        rows={4}
        isEmpty={(d) => d.length === 0}
        empty={<Empty icon={<EmptyArt module="servers" />} title="还没有服务器" description="添加一台服务器，拿到安装命令后在机器上执行即可接入。" />}
      >
        {() => (
          <div className={x.stbl}>
            <div className={`${x.srow} ${x.shead}`} aria-hidden="true">
              <span />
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
                    picked={live.has(s.id)}
                    pickFull={upgradePickFull(live, s.id)}
                    onPick={canPick ? (on) => setPick(s.id, on) : undefined}
                    busy={(token.isPending && token.variables?.id === s.id) || (status.isPending && status.variables?.server.id === s.id)}
                    onOpen={() => navigate(`/servers/${s.id}`)}
                    onToken={() => token.mutate(s)}
                    onToggle={(t) => status.mutate({ server: s, to: t.to, done: t.done })}
                    onRemove={() => setRemoving(s)}
                  />
                )
              })
            )}
            <div className={x.sfoot}>
              {rows.length === list.length ? `共 ${list.length} 台服务器` : `显示 ${rows.length} / 共 ${list.length} 台服务器`}
              {retiredCount > 0 ? `（含已退役 ${retiredCount} 台，顶部统计不含）` : ''} · {online} 台在线
            </div>
          </div>
        )}
      </QueryView>

      {install && <InstallModal secret={install} onClose={() => setInstall(null)} />}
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
        open={confirmUpgrade && chosen.length > 0 && !!target}
        title={`升级 ${chosen.length} 台服务器到 ${target ?? ''}？`}
        body={target ? upgradeConfirmBody(chosen.length, target) : ''}
        confirmLabel="开始升级"
        onConfirm={() => {
          setConfirmUpgrade(false)
          upgrade.mutate(chosen)
        }}
        onCancel={() => setConfirmUpgrade(false)}
      />
    </div>
  )
}

/** 一行一台服务器：勾选 / 名称与说明 / 占用 / 节点 / 心跳 / 操作（一个最该做的按钮 + 「⋯」菜单） */
function ServerRow({
  server: s,
  nodes,
  now,
  picked,
  pickFull,
  onPick,
  busy,
  onOpen,
  onToken,
  onToggle,
  onRemove,
}: {
  server: Server
  nodes: readonly string[]
  now: Date
  picked: boolean
  /** 已勾满一次的上限，这行没勾的不能再勾 */
  pickFull: boolean
  onPick?: (on: boolean) => void
  busy: boolean
  onOpen: () => void
  onToken: () => void
  onToggle: (t: NonNullable<ReturnType<typeof quickToggle>>) => void
  onRemove: () => void
}) {
  const toggle = quickToggle(s.status)
  const status = serverStateView(s, now)
  const meters = serverMeters(s)
  const allMetersNull = meters.every((m) => m.percent === null)
  const nextStep = serverNextStep(s, now)
  const blockNote = upgradeBlockNote(s)
  const noteLines = [...serverNotes(s, now), ...(blockNote ? [blockNote] : [])]
  const offer = upgradeOffer(s)
  const upgradeLine = lastUpgradeLine(s, now)
  const needsToken = s.status === 'draft' && !s.enrolled
  const coverage = serverTransportCoverage(s)
  const canCreateNode = s.status === 'draft' && s.enrolled
  const beatBad = s.status === 'ready' && !s.heartbeat_online
  const goNewNode = () => navigate('/nodes/nodes', { query: { new: s.id } })
  return (
    <section className={`${x.srow} ${x.sline} ${picked ? x.spicked : ''} ${s.status === 'retired' ? x.cardRetired : ''}`} aria-label={`服务器 ${s.name}`}>
      <span className={x.spick}>
        {onPick ? (
          <Checkbox
            small
            aria-label={`选择 ${s.name} 升级`}
            checked={picked}
            disabled={pickFull}
            title={pickFull ? `一次最多升级 ${UPGRADE_BATCH_MAX} 台，先升完这批` : undefined}
            onChange={(e) => onPick(e.target.checked)}
          />
        ) : null}
      </span>

      <div className={x.sname}>
        <button type="button" className={x.snameBtn} aria-label={`${s.name} 详情`} onClick={onOpen}>
          <StatusDot tone={serverStatusTone(s)}>
            <span className={`${css.mono} ${x.snameText}`}>{s.name}</span>
          </StatusDot>
        </button>
        {status.label !== '在线' && <Tag tone={status.tone}>{status.label}</Tag>}
        {offer && !upgradeLine ? <Tag tone="info" title={offer}>可升级</Tag> : null}
        {coverage && coverage.label !== '备用通道已配置' ? <Tag tone={coverage.label === '仅 gRPC' ? 'warn' : coverage.label === '备用通道接管中' ? 'info' : 'neutral'} title={coverage.hint}>{coverage.label}</Tag> : null}
        <div className={x.ssub} title={serverSubtitle(s)}>
          <Region code={s.region_code} city={s.city} /> · {serverSubtitle(s)}
        </div>
        {nextStep ? <div className={x.snote} title={nextStep}>{nextStep}</div> : null}
        {coverage && coverage.label !== '备用通道已配置' ? <div className={x.snote} title={coverage.hint}>{coverage.hint}</div> : null}
        {noteLines.map((n) => (
          <div key={n} className={x.snote} title={n}>
            {n}
          </div>
        ))}
        {upgradeLine ? (
          <div className={x.snote} title={`${upgradeLine.label} ${upgradeLine.text}`}>
            <Tag tone={upgradeLine.tone}>{upgradeLine.label}</Tag> {upgradeLine.text}
          </div>
        ) : null}
      </div>

      <div className={x.sload}>{allMetersNull ? <span className={css.faint}>{meterEmptyText(s)}</span> : <Meters meters={meters} compact />}</div>

      <div className={x.snodes}>
        <span className={css.mono} title="在役：已上线在服务的节点数；容量：这台最多能挂几个节点（草稿、已停用的也占）">
          在役 {s.serving_node_count} / 容量 {s.capacity_nodes}
        </span>
        {nodes.length > 0 ? (
          <div className={x.chips} title={nodes.join('、')}>
            {nodes.slice(0, 2).map((n) => (
              <Tag key={n} className={x.nodeChip}>
                {n}
              </Tag>
            ))}
            {nodes.length > 2 && <Tag>+{nodes.length - 2}</Tag>}
          </div>
        ) : (
          <span className={css.faint}>没有在役节点</span>
        )}
      </div>

      <div className={`${x.sbeat} ${beatBad ? x.sbeatBad : ''}`} title={s.last_heartbeat_at ?? undefined}>
        {s.enrolled || s.last_heartbeat_at ? heartbeatLabel(s.last_heartbeat_at, now) : '—'}
      </div>

      <div className={x.sact}>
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
        {/* 「详情」直接露在行末（2026-11-10 第 3 批），菜单里不再重复它 */}
        <button type="button" className={x.rowLink} onClick={onOpen}>
          详情
        </button>
        <Menu
          label={`${s.name} 的操作`}
          triggerLabel={`${s.name} 的操作`}
          triggerClassName={x.menuBtn}
          trigger={<span aria-hidden="true">⋯</span>}
          align="end"
          entries={[
            ...(s.status !== 'retired' && !needsToken ? [{ key: 'token', label: '安装令牌', disabled: busy, onSelect: onToken }] : []),
            ...(canCreateNode ? [] : s.status === 'ready' ? [{ key: 'node', label: '新建节点', onSelect: goNewNode }] : []),
            ...(toggle ? [{ key: 'toggle', label: toggle.label, disabled: busy, onSelect: () => onToggle(toggle) }] : []),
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
          <Button size="dialog" variant="ghost" onClick={onClose}>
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
