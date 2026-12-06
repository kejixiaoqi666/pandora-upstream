import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Switch } from '../../../ui'
import { chainGroupSchema, chainMemberSchema, memberLabel, moveMember, moveTo, orderMembers, type ChainGroup, type ChainMember } from './chain'
import s from './ChainMembers.module.css'
import { useFailure, useInvalidateNodes } from './queries'
import type { NodeRow } from './schemas'

interface ListProps {
  group: ChainGroup
  nodeById: ReadonlyMap<string, NodeRow>
  /** 给了就在每行末尾显示「移除」；节点列表里的折叠行不给 */
  onRemove?: (m: ChainMember) => void
}

/**
 * 链式组成员列表：拖动左边的手柄排序，开关启用 / 停用，↑↓ 给键盘用。
 * 排序与启停都直接存（`PUT v1/chain-groups/:id/order`、`PATCH v1/chain-members/:id`），存完整体失效刷新；
 * 拖完到刷新回来之间先按新顺序显示（pending），失败就回原样。
 */
export function ChainMemberList({ group: g, nodeById, onRemove }: ListProps) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const [pending, setPending] = useState<string[] | null>(null)
  const [dragId, setDragId] = useState<string | null>(null)
  const [overId, setOverId] = useState<string | null>(null)

  const patch = useMutation({
    mutationFn: ({ m, enabled }: { m: ChainMember; enabled: boolean }) => api.request(`v1/chain-members/${m.id}`, chainMemberSchema, { method: 'PATCH', body: { row_version: m.row_version, enabled } }),
    onSuccess: () => void invalidate(),
    onError: (e) => {
      fail(e)
      void invalidate()
    },
  })
  const reorder = useMutation({
    mutationFn: (ids: string[]) => api.request(`v1/chain-groups/${g.id}/order`, chainGroupSchema, { method: 'PUT', body: { member_ids: ids } }),
    onError: (e) => fail(e),
    onSettled: async () => {
      await invalidate()
      setPending(null)
    },
  })

  const members = orderMembers(g.members, pending)
  const ids = members.map((m) => m.id)
  const busy = reorder.isPending || patch.isPending

  const commit = (next: string[]) => {
    setPending(next)
    reorder.mutate(next)
  }
  const drop = (target: string) => {
    const from = dragId ? ids.indexOf(dragId) : -1
    const to = ids.indexOf(target)
    setDragId(null)
    setOverId(null)
    if (from < 0 || to < 0 || from === to) return
    commit(moveTo(ids, from, to))
  }

  return (
    <div className={s.list} role="list" aria-label={`链式组 ${g.name} 的落地`}>
      <div className={s.head} aria-hidden="true">
        <span />
        <span>编号</span>
        <span>线路名</span>
        <span>倍率</span>
        <span>链路</span>
        <span>启用</span>
        <span />
      </div>
      {members.length === 0 && <div className={s.empty}>还没有落地节点，订阅里入口节点仍发布自己的线路。</div>}
      {members.map((m, i) => {
        const landing = nodeById.get(m.landing_node_id)?.name
        const label = memberLabel(m, landing)
        return (
          <div
            key={m.id}
            role="listitem"
            className={`${s.row} ${dragId === m.id ? s.dragging : ''} ${overId === m.id && dragId !== m.id ? s.over : ''} ${m.enabled ? '' : s.off}`}
            draggable={!busy}
            onDragStart={(e) => {
              e.dataTransfer.effectAllowed = 'move'
              // Firefox 不带数据就不开始拖动
              e.dataTransfer.setData('text/plain', m.id)
              setDragId(m.id)
            }}
            onDragOver={(e) => {
              if (!dragId) return
              e.preventDefault()
              e.dataTransfer.dropEffect = 'move'
              if (overId !== m.id) setOverId(m.id)
            }}
            onDrop={(e) => {
              e.preventDefault()
              drop(m.id)
            }}
            onDragEnd={() => {
              setDragId(null)
              setOverId(null)
            }}
          >
            <button type="button" className={s.handle} disabled={busy} aria-label={`拖动调整落地 ${m.code} 的顺序`} title="按住拖动排序" tabIndex={-1}>
              ⠿
            </button>
            <span>{m.code}</span>
            <span className={s.name} title={label}>
              {label}
              {landing && landing !== label && <span className={s.sub}>落地：{landing}</span>}
            </span>
            <span>×{m.traffic_rate_factor}</span>
            <span>{m.link_port ? `:${m.link_port}` : '未开通'}</span>
            <Switch aria-label={`启用落地 ${m.code}`} checked={m.enabled} disabled={busy} onChange={(e) => patch.mutate({ m, enabled: e.target.checked })} />
            <span className={s.actions}>
              <Button size="xs" variant="text" disabled={busy || i === 0} aria-label={`上移落地 ${m.code}`} onClick={() => commit(moveMember(ids, i, -1))}>
                ↑
              </Button>
              <Button size="xs" variant="text" disabled={busy || i === ids.length - 1} aria-label={`下移落地 ${m.code}`} onClick={() => commit(moveMember(ids, i, 1))}>
                ↓
              </Button>
              {onRemove && (
                <Button size="xs" variant="danger" disabled={busy} onClick={() => onRemove(m)}>
                  移除
                </Button>
              )}
            </span>
          </div>
        )
      })}
    </div>
  )
}

/** 节点列表里入口节点下面的折叠行：「链式组 · N 个落地」，点开是可拖动排序、可启停的成员列表 */
export function ChainFold({ group, nodeById }: { group: ChainGroup; nodeById: ReadonlyMap<string, NodeRow> }) {
  const [open, setOpen] = useState(false)
  const on = group.members.filter((m) => m.enabled).length
  return (
    <div className={s.fold}>
      <button type="button" className={s.foldBar} aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className={`${s.caret} ${open ? s.caretOpen : ''}`} aria-hidden="true">
          ▸
        </span>
        <span>
          链式组「{group.name}」· {group.members.length} 个落地，启用 {on} 个{group.enabled ? '' : '（整组已停用）'}
        </span>
      </button>
      {open && (
        <div className={s.foldBody}>
          <ChainMemberList group={group} nodeById={nodeById} />
        </div>
      )}
    </div>
  )
}
