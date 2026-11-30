import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, ConfirmModal, Empty, Input, Modal, QueryView, Select, Switch, Tag, useToast } from '../../../ui'
import { EmptyArt, PageActions } from '../../kit'
import { CHAIN_LINK_LABEL, CHAIN_LINK_PROTOCOLS, chainGroupSchema, memberLabel, parseFactor, chainMemberSchema, type ChainGroup, type ChainLinkProtocol, type ChainMember } from './chain'
import { ChainMemberList } from './ChainMembers'
import x from './infra.module.css'
import css from './nodes.module.css'
import { useChainGroups, useFailure, useIntentKey, useInvalidateNodes, useNodes } from './queries'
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
      <div className={x.bar}>
        <span>{groups.data ? `${groups.data.length} 个链式组 · 入口一个端口，带多个落地` : '链式组'}</span>
      </div>

      <QueryView query={groups} rows={3} isEmpty={(d) => d.length === 0} empty={<Empty icon={<EmptyArt module="nodes" />} title="还没有链式组" description="选一个入口节点建组，再加落地节点：订阅里每个落地一条线路，共用入口的一个端口。" />}>
        {(list) => (
          <div className={css.stack}>
            {list.map((g) => (
              <section key={g.id} className={x.card} aria-label={`链式组 ${g.name}`}>
                <div className={x.ch}>
                  <b>{g.name}</b>
                  <span className={css.faint}>{g.members.length} 个落地</span>
                  <Tag tone="info">{CHAIN_LINK_LABEL[g.link_protocol]}</Tag>
                  {!g.enabled && <Tag tone="warn">已停用</Tag>}
                  <span className={css.spacer} />
                  <Switch aria-label={`启用链式组 ${g.name}`} checked={g.enabled} disabled={toggle.isPending} onChange={() => toggle.mutate(g)} />
                </div>
                <div className={x.cs}>入口：{nodeById.get(g.entry_node_id)?.name ?? '（入口节点已删除）'}</div>
                <Members group={g} nodeById={nodeById} allNodes={nodes.data?.nodes ?? []} entryIds={new Set(list.map((o) => o.entry_node_id))} />
                <div className={x.cf}>
                  <span className={css.spacer} />
                  <Button size="sm" variant="secondary" onClick={() => setEditing(g)}>
                    编辑
                  </Button>
                  <Button size="sm" variant="secondary" disabled={remove.isPending} onClick={() => setRemoving(g)}>
                    删除
                  </Button>
                </div>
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

  const used = new Set(g.members.map((m) => m.landing_node_id))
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
      <div className={css.grid2}>
        <Select label="加入落地节点" value={pick} disabled={add.isPending} onChange={(e) => setPick(e.target.value)} options={[{ value: '', label: candidates.length ? '选择节点…' : '没有可加入的节点' }, ...candidates.map((n) => ({ value: n.id, label: n.name }))]} />
        <div>
          <Button size="sm" variant="secondary" busy={add.isPending} disabled={!pick} onClick={() => add.mutate(pick)}>
            加入
          </Button>
        </div>
      </div>
      <ConfirmModal
        open={removing !== null}
        title={`移除落地「${removing ? memberLabel(removing, nodeById.get(removing.landing_node_id)?.name) : ''}」？`}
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
          <Button size="dialog" variant="ghost" onClick={onClose}>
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

  const save = useMutation({
    mutationFn: async () => {
      for (const m of g.members) {
        const factor = parseFactor(rates[m.id] ?? '')
        const memberName = (names[m.id] ?? '').trim()
        const changed = factor !== m.traffic_rate_factor || memberName !== (m.name ?? '')
        if (changed) {
          await api.request(`v1/chain-members/${m.id}`, chainMemberSchema, { method: 'PATCH', body: { row_version: m.row_version, traffic_rate_factor: factor, name: memberName || null } })
        }
      }
      if (name.trim() !== g.name) await api.request(`v1/chain-groups/${g.id}`, chainGroupSchema, { method: 'PATCH', body: { row_version: g.row_version, name: name.trim() } })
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
    setErrors({})
    save.mutate()
  }

  return (
    <Modal
      open
      onClose={onClose}
      size={520}
      title="编辑链式组"
      actions={
        <>
          <Button size="dialog" variant="ghost" onClick={onClose}>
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
          <div key={m.id} className={css.grid2}>
            <Input label={`编号 ${m.code} 线路名（留空用落地节点名）`} value={names[m.id] ?? ''} disabled={save.isPending} onChange={(e) => setNames({ ...names, [m.id]: e.target.value })} />
            <Input label="倍率" mono value={rates[m.id] ?? ''} disabled={save.isPending} onChange={(e) => setRates({ ...rates, [m.id]: e.target.value })} />
          </div>
        ))}
        {errors.rates && <span role="alert">{errors.rates}</span>}
        <div className={css.faint}>倍率只影响订阅里显示的数；扣量按入口节点的倍率，成员倍率暂不参与扣量。</div>
      </div>
    </Modal>
  )
}
