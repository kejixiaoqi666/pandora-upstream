import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, ConfirmModal, Empty, Input, Menu, Modal, QueryView, Select, Switch, Tag, useToast } from '../../../ui'
import { EmptyArt, PageActions, StatusDot } from '../../kit'
import { formatDateTime } from '../../../core/format'
import { CHAIN_LINK_LABEL, CHAIN_LINK_PROTOCOLS, ROUTE_EXIT_LABEL, type RouteExit, chainGroupSchema, memberRoutePatch, memberLabel, parseFactor, chainMemberSchema, type ChainGroup, type ChainLinkProtocol, type ChainMember } from './chain'
import { ChainExternalAdd } from './ChainExternalAdd'
import { ChainMemberList } from './ChainMembers'
import x from './infra.module.css'
import css from './nodes.module.css'
import { ruleBrief } from './routing'
import { useChainGroups, useFailure, useGroupRouting, useIntentKey, useInvalidateNodes, useNodes, useRouteGroups } from './queries'
import { deletedResponse, okResponse, type NodeRow } from './schemas'

/** 能当入口的协议（后端 service 同口径）：入口要在 443 上同端口服务多个落地 */
const ENTRY_TYPES = ['mieru', 'anytls', 'vless']

/** 入口链式组：一个入口节点（一个端口）带多个落地，订阅里一个落地一条线路 */
export function ChainTab() {
  const groups = useChainGroups()
  const nodes = useNodes()
  const [creating, setCreating] = useState(false)
  const [editing, setEditing] = useState<ChainGroup | null>(null)
  const [removing, setRemoving] = useState<ChainGroup | null>(null)
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()

  const nodeById = useMemo(() => new Map((nodes.data?.nodes ?? []).map((n) => [n.id, n])), [nodes.data])
  const remove = useMutation({
    mutationFn: (g: ChainGroup) => api.delete(`v1/chain-groups/${g.id}`, deletedResponse, { body: { row_version: g.row_version } }).then(() => g),
    onSuccess: (g) => {
      toast(`链式组「${g.name}」已删除，入口节点恢复发布自己的线路`)
      void invalidate()
    },
    onError: (e) => {
      fail(e)
      void invalidate()
    },
  })

  const toggle = useMutation({
    mutationFn: (g: ChainGroup) => api.request(`v1/chain-groups/${g.id}`, chainGroupSchema, { method: 'PATCH', body: { row_version: g.row_version, enabled: !g.enabled } }),
    onSuccess: () => void invalidate(),
    onError: (e) => {
      fail(e)
      void invalidate()
    },
  })

  return (
    <div className={css.stack}>
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setCreating(true)}>
          新建链式组
        </Button>
      </PageActions>
      <QueryView query={groups} rows={3} isEmpty={(d) => d.length === 0} empty={<Empty bare icon={<EmptyArt module="nodes" />} title="还没有链式组" description="选一个入口节点建组，再加落地节点：订阅里每个落地一条线路，共用入口的一个端口。" />}>
        {(list) => (
          <div className={css.stack}>
            {list.map((g) => (
              <section key={g.id} className={x.chainGroup} aria-label={`链式组 ${g.name}`}>
                <div className={x.ch}>
                  <b>{g.name}</b>
                  <span className={css.faint}>
                    {g.members.length} 个落地 · {CHAIN_LINK_LABEL[g.link_protocol]}
                  </span>
                  {!g.enabled && <Tag tone="warn">已停用</Tag>}
                  <span className={css.spacer} />
                  <Switch aria-label={`启用链式组 ${g.name}`} checked={g.enabled} disabled={toggle.isPending} onChange={() => toggle.mutate(g)} />
                  <Button size="sm" variant="text" onClick={() => setEditing(g)}>
                    编辑
                  </Button>
                  <Menu
                    label={`${g.name} 的操作`}
                    triggerLabel={`${g.name} 的操作`}
                    triggerClassName={x.menuBtn}
                    trigger={<span aria-hidden="true">⋯</span>}
                    align="end"
                    entries={[{ key: 'delete', label: '删除', danger: true, disabled: remove.isPending, onSelect: () => setRemoving(g) }]}
                  />
                </div>
                <div className={x.cs}>入口：{nodeById.get(g.entry_node_id)?.name ?? '（入口节点已删除）'}</div>
                {g.route_note && <div className={x.note}>{g.route_note}</div>}
                {g.route_exits.length > 0 && <RouteExits exits={g.route_exits} />}
                <Members group={g} nodeById={nodeById} allNodes={nodes.data?.nodes ?? []} entryIds={new Set(list.map((o) => o.entry_node_id))} />
              </section>
            ))}
          </div>
        )}
      </QueryView>

      {creating && <CreateModal nodes={nodes.data?.nodes ?? []} entryIds={new Set((groups.data ?? []).map((g) => g.entry_node_id))} onClose={() => setCreating(false)} />}
      {editing !== null && <EditModal group={editing} onClose={() => setEditing(null)} />}
      <ConfirmModal
        open={removing !== null}
        title={`删除链式组「${removing?.name ?? ''}」？`}
        body="组和成员一起删除，编号不再复用；入口节点恢复发布自己的线路。已拉取过订阅的客户端要更新订阅。"
        confirmLabel="删除链式组"
        tone="danger"
        onConfirm={() => {
          if (removing) remove.mutate(removing)
          setRemoving(null)
        }}
        onCancel={() => setRemoving(null)}
      />
    </div>
  )
}

function Members({ group: g, nodeById, allNodes, entryIds }: { group: ChainGroup; nodeById: Map<string, NodeRow>; allNodes: NodeRow[]; entryIds: Set<string> }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const addIntent = useIntentKey()
  const [pick, setPick] = useState('')
  const [removing, setRemoving] = useState<ChainMember | null>(null)
  const [importing, setImporting] = useState(false)

  const used = new Set(g.members.flatMap((m) => (m.landing_node_id ? [m.landing_node_id] : [])))
  const candidates = allNodes.filter((n) => n.serving_status !== 'retired' && !used.has(n.id) && !entryIds.has(n.id))

  const add = useMutation({
    mutationFn: (landing: string) => api.post(`v1/chain-groups/${g.id}/members`, chainMemberSchema, { body: { landing_node_id: landing }, idempotencyKey: addIntent.keyFor([g.id, landing]) }),
    onSuccess: () => {
      addIntent.reset()
      setPick('')
      toast('已加入落地节点')
      void invalidate()
    },
    onError: (e) => fail(e, { intent: addIntent }),
  })
  const drop = useMutation({
    mutationFn: (m: ChainMember) => api.delete(`v1/chain-members/${m.id}`, deletedResponse, { body: { row_version: m.row_version } }),
    onSuccess: () => {
      toast('已移除，编号不再复用')
      void invalidate()
    },
    onError: (e) => {
      fail(e)
      void invalidate()
    },
  })

  return (
    <>
      <ChainMemberList group={g} nodeById={nodeById} onRemove={setRemoving} />
      {/* 下拉框与「加入」底边对齐、同高、紧贴（全局 .field-action） */}
      <div className="field-action">
        <Select label="加入落地节点" value={pick} disabled={add.isPending} onChange={(e) => setPick(e.target.value)} options={[{ value: '', label: candidates.length ? '选择节点…' : '没有可加入的节点' }, ...candidates.map((n) => ({ value: n.id, label: n.name }))]} />
        <Button variant="secondary" busy={add.isPending} disabled={!pick} onClick={() => add.mutate(pick)}>
          加入
        </Button>
      </div>
      {/* 导入按钮不放进上面那组：.field-action 只比较输入框与最后一个按钮（浏览器 L4 检查） */}
      <div>
        <Button variant="text" onClick={() => setImporting(true)}>
          导入外部落地
        </Button>
      </div>
      {importing && <ChainExternalAdd group={g} onClose={() => setImporting(false)} />}
      <ConfirmModal
        open={removing !== null}
        title={`移除落地「${removing ? memberLabel(removing, removing.landing_node_id ? nodeById.get(removing.landing_node_id)?.name : undefined) : ''}」？`}
        body="订阅里这条线路消失；它的编号不再复用。"
        confirmLabel="移除"
        tone="danger"
        onConfirm={() => {
          if (removing) drop.mutate(removing)
          setRemoving(null)
        }}
        onCancel={() => setRemoving(null)}
      />
    </>
  )
}

function CreateModal({ nodes, entryIds, onClose }: { nodes: NodeRow[]; entryIds: Set<string>; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const intent = useIntentKey()
  const [name, setName] = useState('')
  const [entry, setEntry] = useState('')
  const [protocol, setProtocol] = useState<ChainLinkProtocol>('ss2022')
  const [setRole, setSetRole] = useState(true)
  const [errors, setErrors] = useState<Record<string, string>>({})

  const candidates = nodes.filter((n) => n.serving_status !== 'retired' && n.node_type !== null && ENTRY_TYPES.includes(n.node_type) && !entryIds.has(n.id))

  const save = useMutation({
    mutationFn: async () => {
      const node = nodes.find((n) => n.id === entry)
      // 入口节点所在服务器必须是入口角色，先设好再建组
      if (setRole && node?.server_id) await api.request(`v1/servers/${node.server_id}/role`, okResponse, { method: 'PUT', body: { role: 'entry' } })
      return api.post('v1/chain-groups', chainGroupSchema, { body: { name: name.trim(), entry_node_id: entry, link_protocol: protocol }, idempotencyKey: intent.keyFor([name, entry, protocol]) })
    },
    onSuccess: () => {
      intent.reset()
      toast('链式组已创建，接着加落地节点')
      void invalidate()
      onClose()
    },
    onError: (e) => fail(e, { intent, fields: setErrors }),
  })

  const submit = () => {
    if (!name.trim()) return setErrors({ name: '名称必填' })
    if (!entry) return setErrors({ entry_node_id: '请选择入口节点' })
    setErrors({})
    save.mutate()
  }

  return (
    <Modal
      open
      onClose={onClose}
      size={480}
      title="新建链式组"
      actions={
        <>
          <Button size="dialog" variant="text" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={save.isPending} onClick={submit}>
            创建
          </Button>
        </>
      }
    >
      <div className={css.stack}>
        <Input label="名称" value={name} error={errors.name} disabled={save.isPending} onChange={(e) => setName(e.target.value)} placeholder="如 日本入口" />
        <Select
          label="入口节点"
          value={entry}
          error={errors.entry_node_id}
          disabled={save.isPending}
          onChange={(e) => setEntry(e.target.value)}
          options={[{ value: '', label: candidates.length ? '选择入口节点…' : '没有可用的入口节点（需 Mieru / AnyTLS / VLESS）' }, ...candidates.map((n) => ({ value: n.id, label: `${n.name} · ${n.node_type}` }))]}
        />
        <Select label="链路协议（入口到落地）" value={protocol} disabled={save.isPending} onChange={(e) => setProtocol(e.target.value as ChainLinkProtocol)} options={CHAIN_LINK_PROTOCOLS.map((p) => ({ value: p, label: p === 'reality' ? `${CHAIN_LINK_LABEL[p]}（暂未开通）` : CHAIN_LINK_LABEL[p] }))} />
        <Checkbox label="把入口节点所在服务器设为入口角色" checked={setRole} disabled={save.isPending} onChange={(e) => setSetRole(e.target.checked)} />
        <div className={css.faint}>入口节点建组后订阅只发布各落地线路；用量只在入口扣，落地不扣。</div>
      </div>
    </Modal>
  )
}

function EditModal({ group: g, onClose }: { group: ChainGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const [name, setName] = useState(g.name)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [rates, setRates] = useState<Record<string, string>>(() => Object.fromEntries(g.members.map((m) => [m.id, String(m.traffic_rate_factor)])))
  const [names, setNames] = useState<Record<string, string>>(() => Object.fromEntries(g.members.map((m) => [m.id, m.name ?? ''])))
  const routeGroups = useRouteGroups()
  const [picks, setPicks] = useState<Record<string, string>>(() => Object.fromEntries(g.members.map((m) => [m.id, m.route_group_id ?? ''])))
  const [offs, setOffs] = useState<Record<string, string[]>>(() => Object.fromEntries(g.members.map((m) => [m.id, m.route_rules_off])))
  const [routeOn, setRouteOn] = useState(g.route_enabled)
  const anyPick = g.members.some((m) => picks[m.id])
  // 本次弹窗里已经存成功的落地（PATCH 回包）。比对与版本号以它为准、其余仍用打开时的快照：上次保存只存上一部分后再按保存，
  // 已存上的不重发、不会撞自己的版本号；别人中途改过的照旧带快照版本号，后端回冲突提示载入最新，不会被悄悄覆盖
  const [saved, setSaved] = useState<Record<string, ChainMember>>({})

  const save = useMutation({
    mutationFn: async () => {
      for (const snap of g.members) {
        const m = saved[snap.id] ?? snap
        const factor = parseFactor(rates[m.id] ?? '')
        const memberName = (names[m.id] ?? '').trim()
        const route = memberRoutePatch(m, picks[m.id] ?? '', offs[m.id] ?? [])
        const changed = factor !== m.traffic_rate_factor || memberName !== (m.name ?? '') || Object.keys(route).length > 0
        if (changed) {
          const next = await api.request(`v1/chain-members/${m.id}`, chainMemberSchema, { method: 'PATCH', body: { row_version: m.row_version, traffic_rate_factor: factor, name: memberName || null, ...route } })
          setSaved((prev) => ({ ...prev, [m.id]: next }))
        }
      }
      // 名称与路由总开关合成一次改组请求（先存完各落地的选择，打开时后端才看得到），没变就不发
      const patch = { ...(name.trim() !== g.name ? { name: name.trim() } : {}), ...(routeOn !== g.route_enabled ? { route_enabled: routeOn } : {}) }
      if (Object.keys(patch).length > 0) await api.request(`v1/chain-groups/${g.id}`, chainGroupSchema, { method: 'PATCH', body: { row_version: g.row_version, ...patch } })
    },
    onSuccess: () => {
      toast('链式组已保存')
      void invalidate()
      onClose()
    },
    onError: (e) => {
      fail(e, { fields: setErrors })
      void invalidate()
    },
  })

  const submit = () => {
    if (!name.trim()) return setErrors({ name: '名称必填' })
    const bad = g.members.find((m) => parseFactor(rates[m.id] ?? '') === null)
    if (bad) return setErrors({ rates: `编号 ${bad.code} 的倍率要大于 0，最多两位小数` })
    if (routeOn && !anyPick) return setErrors({ route_enabled: '先给落地选路由组再打开' })
    setErrors({})
    save.mutate()
  }

  return (
    <Modal
      open
      onClose={onClose}
      size={640}
      title="编辑链式组"
      actions={
        <>
          <Button size="dialog" variant="text" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={save.isPending} onClick={submit}>
            保存
          </Button>
        </>
      }
    >
      <div className={css.stack}>
        <Input label="名称" value={name} error={errors.name} disabled={save.isPending} onChange={(e) => setName(e.target.value)} />
        {g.members.map((m) => (
          <div key={m.id} className={css.stack}>
            <div className={css.grid3}>
              <Input label={`编号 ${m.code} 线路名（留空用落地节点名）`} value={names[m.id] ?? ''} disabled={save.isPending} onChange={(e) => setNames({ ...names, [m.id]: e.target.value })} />
              <Input label="倍率" mono value={rates[m.id] ?? ''} disabled={save.isPending} onChange={(e) => setRates({ ...rates, [m.id]: e.target.value })} />
              <Select
                label="路由组"
                value={picks[m.id] ?? ''}
                disabled={save.isPending}
                onChange={(e) => {
                  const next = { ...picks, [m.id]: e.target.value }
                  setPicks(next)
                  setOffs({ ...offs, [m.id]: [] })
                  if (!g.members.some((o) => next[o.id])) setRouteOn(false)
                }}
                options={[{ value: '', label: '不选（全走落地）' }, ...(routeGroups.data ?? []).map((r) => ({ value: r.id, label: r.name }))]}
              />
            </div>
            {picks[m.id] && <RuleChecks groupId={picks[m.id]!} off={offs[m.id] ?? []} disabled={save.isPending} onChange={(off) => setOffs({ ...offs, [m.id]: off })} />}
          </div>
        ))}
        {errors.rates && <span role="alert">{errors.rates}</span>}
        <div className={css.faint}>倍率只影响订阅里显示的数；扣量按入口节点的倍率，成员倍率暂不参与扣量。</div>
        {errors.route_group_id && <span role="alert">{errors.route_group_id}</span>}
        {errors.route_rules_off && <span role="alert">{errors.route_rules_off}</span>}
        <Checkbox label="开启路由：各落地命中所选路由组规则的流量改走它的出站，没命中的、没选路由组的落地照旧去落地" checked={routeOn} disabled={save.isPending || !anyPick} onChange={(e) => setRouteOn(e.target.checked)} />
        {errors.route_enabled && <span role="alert">{errors.route_enabled}</span>}
        <div className={css.faint}>关掉开关就恢复原来的链式；路由组的规则和出站在「路由」里改。</div>
      </div>
    </Modal>
  )
}

/** 一个落地在所选路由组里用哪些规则：默认全勾；不勾的规则这个落地不用，命中的流量照旧走落地本身 */
function RuleChecks({ groupId, off, disabled, onChange }: { groupId: string; off: readonly string[]; disabled: boolean; onChange: (off: string[]) => void }) {
  const routing = useGroupRouting(groupId)
  if (routing.isPending) return <div className={css.faint}>正在读取路由组规则…</div>
  if (routing.isError) return <div className={css.faint}>路由组规则读取失败，保存时不改这个落地的规则勾选</div>
  const rules = routing.data.routes.filter((r) => r.enabled && r.key)
  if (rules.length === 0) return <div className={css.faint}>这个路由组没有启用的规则</div>
  const valid = new Set(rules.map((r) => r.key!))
  const toggle = (key: string, on: boolean) => {
    // 只保留路由组当前还有的键：规则改过后旧键作废，不再提交
    const kept = off.filter((k) => valid.has(k) && k !== key)
    onChange(on ? kept : [...kept, key])
  }
  return (
    <div className={css.stack}>
      <div className={css.faint}>这个落地用哪些规则（不勾的走落地本身）：</div>
      {rules.map((r, i) => (
        <Checkbox key={`${r.key}-${i}`} label={ruleBrief(r)} checked={!off.includes(r.key!)} disabled={disabled} onChange={(e) => toggle(r.key!, e.target.checked)} />
      ))}
    </div>
  )
}

/** 解锁出口状态：故障的出口规则暂停、走落地，恢复后自动注回；组开着路由时才有 */
function RouteExits({ exits }: { exits: RouteExit[] }) {
  const down = exits.filter((e) => e.state === 'down')
  return (
    <div className={x.cs}>
      解锁出口：
      {/* 正常的只写名字；有状况的带状态点与状态字（design-spec 第 3 节：只有出问题的地方上色），不用跟在名字后面的标签 */}
      {exits.map((e, i) => (
        <span key={e.tag} title={e.error || undefined}>
          {i > 0 && '、'}
          {e.state === 'ok' ? (
            e.tag
          ) : (
            <StatusDot tone={e.state === 'down' ? 'bad' : 'off'}>
              {e.tag} {ROUTE_EXIT_LABEL[e.state]}
            </StatusDot>
          )}
        </span>
      ))}
      {down.length > 0 && (
        <div className={x.note}>
          {down.map((e) => `${e.tag} 自 ${e.since ? formatDateTime(e.since) : '—'} 故障${e.error ? `（${e.error}）` : ''}`).join('；')}：指向它的规则已暂停，命中的流量走落地，恢复后自动打开。
        </div>
      )}
    </div>
  )
}
