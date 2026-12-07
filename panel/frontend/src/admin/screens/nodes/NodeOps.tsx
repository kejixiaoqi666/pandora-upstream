import { PauseCircleIcon, PlayCircleIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Input, Modal, Region, Select, useToast } from '../../../ui'
import { Callout, DangerRow } from '../../kit'
import css from './detail.module.css'
import x from './infra.module.css'
import { activateBlock, canActivate, revokeScope, UNBOUND_HINT } from './logic'
import { activationHint, bindBlock, bindBody, freePort, serverPickOptions, portHint, usedPorts, validateBind } from './bind'
import { endsIntent, fetchNodeRow, useFailure, useIntentKey, useInvalidateNodes, useNodes, usePools, useServers } from './queries'
import { adminNodeSchema, batchStatusResponse, deletedResponse, okResponse, type NodeRow } from './schemas'

type Pending = 'revoke' | 'unbind' | 'delete' | null

/** 显示成功 toast：池绑了套餐时说明影响范围 */
function activationServeToast(
  node: Pick<NodeRow, 'pools'>,
  pools: readonly { id: string; name: string; plan_names: string[] }[] | undefined,
): string {
  const fallback = '已显示：节点进入服务，服务器已就绪'
  if (node.pools.length === 0) return fallback
  const ids = new Set(node.pools.map((p) => p.id))
  const names = [...new Set((pools ?? []).filter((p) => ids.has(p.id)).flatMap((p) => p.plan_names))]
  if (names.length === 0) return fallback
  const poolName = node.pools.map((p) => p.name).join('、')
  const listed = names.length <= 3 ? names.join('、') : `${names.slice(0, 3).join('、')}等 ${names.length} 个`
  return `已显示：节点进入服务。权限组「${poolName}」绑定的套餐（${listed}）的用户更新订阅后就能用到这条线路`
}

/** 详情页头部：显示 / 隐藏（隐藏的节点不论草稿还是已停用，显示都走 activate） */
export function NodeHeaderAction({ node }: { node: NodeRow }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const pools = usePools()
  const activateIntent = useIntentKey()
  const toggleIntent = useIntentKey()
  const blocked = activateBlock(node)
  // 平时经 ref 读当前行的 row_version；撤销时详情可能还没重取完（真站 11-29 撞过 409），先向服务端取最新一行
  const nodeRef = useRef(node)
  useEffect(() => {
    nodeRef.current = node
  }, [node])

  const activate = useMutation({
    mutationFn: async (from: 'button' | 'undo') => {
      const fresh = from === 'undo' ? await fetchNodeRow(api, node.id) : null
      const body = { row_version: fresh?.row_version ?? nodeRef.current.row_version }
      return api.post(`v1/nodes/${node.id}/activate`, adminNodeSchema, { body, idempotencyKey: activateIntent.keyFor([node.id, body]) })
    },
    onSuccess: (r) => {
      activateIntent.reset()
      if (r.warnings) r.warnings.forEach((w) => toast(activationHint(w)))
      else toast(activationServeToast(node, pools.data))
      void invalidate()
    },
    onError: (e) => {
      fail(e, { intent: activateIntent })
      void invalidate()
    },
  })

  const toggle = useMutation({
    mutationFn: (serving_status: 'active' | 'disabled') => {
      const body = { items: [{ id: node.id, row_version: nodeRef.current.row_version }], serving_status }
      return api.post('v1/nodes/status:batch', batchStatusResponse, { body, idempotencyKey: toggleIntent.keyFor(body) })
    },
    onSuccess: (_, serving_status) => {
      toggleIntent.reset()
      // 隐藏不再确认（第 3 批轻量化）：直接生效，toast 带「撤销」，撤销就是重新显示
      if (serving_status === 'active') toast('已显示，心跳正常后开始下发给用户')
      else toast('已隐藏，不再下发给用户', 'ok', { action: { label: '撤销', onClick: () => activate.mutate('undo') } })
      void invalidate()
    },
    onError: (e) => {
      fail(e, { intent: toggleIntent })
      void invalidate()
    },
  })

  if (node.serving_status === 'retired') return null

  const busy = activate.isPending || toggle.isPending

  if (canActivate(node)) {
    return (
      <Button
        size="sm"
        variant="secondary"
        icon={PlayCircleIcon}
        busy={busy}
        disabled={blocked !== null}
        title={blocked ?? undefined}
        onClick={() => activate.mutate('button')}
      >
        显示节点
      </Button>
    )
  }

  if (node.serving_status === 'active') {
    return (
      <Button size="sm" variant="secondary" icon={PauseCircleIcon} busy={busy} onClick={() => toggle.mutate('disabled')}>
        隐藏节点
      </Button>
    )
  }

  return null
}

/** 「身份与操作」里的所在服务器：绑定 / 改绑弹窗与解绑入口（解绑确认框在 NodeOps）；能不能操作只看 bindBlock（后端 movable） */
function NodeServerBinding({
  node,
  onUnbindRequest,
  unbindBusy,
}: {
  node: NodeRow
  onUnbindRequest: () => void
  unbindBusy: boolean
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const location = useHashLocation()
  const servers = useServers()
  const nodes = useNodes()
  const bindIntent = useIntentKey()

  const nodeList = nodes.data?.nodes ?? []
  const bound = node.server_id != null
  const block = bindBlock(node)
  const autoOpenBind = location.query.get('bind') === '1' && !bound && block === null

  const [bindOpen, setBindOpen] = useState(autoOpenBind)
  const [serverId, setServerId] = useState(() => node.server_id ?? '')
  const [port, setPort] = useState(() => (node.server_port ? String(node.server_port) : ''))
  const [portManual, setPortManual] = useState(false)
  const [errors, setErrors] = useState<Record<string, string>>({})

  const desc = bound
    ? `当前：${node.server_name ?? '服务器'}${node.server_port ? ` · 端口 ${node.server_port}` : ''}`
    : UNBOUND_HINT
  const descWithBlock = block ? `${desc} · ${block}` : desc
  const selectedServer = (servers.data ?? []).find((s) => s.id === serverId)

  const applyDefaultPort = (sid: string) => {
    setPort(String(freePort(sid, nodeList, node.id)))
  }

  const openBind = () => {
    const sid = node.server_id ?? ''
    setServerId(sid)
    setPort(node.server_port ? String(node.server_port) : '')
    setPortManual(false)
    setErrors({})
    setBindOpen(true)
  }

  useEffect(() => {
    if (location.query.get('bind') !== '1') return
    const query: Record<string, string> = {}
    location.query.forEach((value, key) => {
      if (key !== 'bind') query[key] = value
    })
    navigate(location.path, { query, replace: true })
  }, [location.path, location.query])

  const bind = useMutation({
    mutationFn: (body: ReturnType<typeof bindBody>) =>
      api.post(`v1/nodes/${node.id}/bind`, adminNodeSchema, { body, idempotencyKey: bindIntent.keyFor([node.id, body]) }),
    onSuccess: (r) => {
      bindIntent.reset()
      if (r.warnings?.length) r.warnings.forEach((w) => toast(w))
      else toast(r.serving_status === 'active' ? '已改绑服务器，节点照常显示' : '已绑定服务器：打开显示后开始下发')
      setBindOpen(false)
      void invalidate()
    },
    onError: (error) => {
      if (isApiError(error, 'conflict') && (error.fields.server_port || error.fields.capacity_nodes)) {
        setErrors({ ...error.fields })
        if (endsIntent(error)) bindIntent.reset()
        return
      }
      fail(error, { fields: setErrors, intent: bindIntent })
      void invalidate()
    },
  })

  const submitBind = () => {
    const found = validateBind(serverId, port)
    setErrors(found)
    if (Object.keys(found).length) return
    bind.mutate(bindBody(node, serverId, port))
  }

  return (
    <>
      <div className={css.bindingRow}>
        <div className={css.bindingBody}>
          <b className={css.bindingTitle}>所在服务器</b>
          <small className={css.bindingDescription}>{descWithBlock}</small>
        </div>
        <Button size="sm" variant="secondary" disabled={block !== null} title={block ?? undefined} onClick={openBind}>
          {bound ? '改绑' : '绑定服务器'}
        </Button>
      </div>
      {bound && (
        <DangerRow
          title="解绑服务器"
          description="这台服务器不再运行这个节点，端口随之释放，节点转为隐藏；协议配置、权限组与路由都保留，之后可以再绑定。"
          actionLabel="解绑"
          busy={unbindBusy}
          disabled={block !== null}
          onAction={onUnbindRequest}
        />
      )}
      <Modal
        open={bindOpen}
        onClose={() => !bind.isPending && setBindOpen(false)}
        size="md"
        title={bound ? `改绑服务器 · ${node.name}` : `绑定服务器 · ${node.name}`}
      >
        <div className={css.stack}>
          <Select
            label="服务器"
            placeholder="选择服务器"
            value={serverId}
            error={errors.server_id ?? errors.capacity_nodes}
            disabled={bind.isPending}
            onChange={(e) => {
              const nextId = e.target.value
              setServerId(nextId)
              if (nextId && !portManual) applyDefaultPort(nextId)
              setErrors((er) => {
                const next = { ...er }
                delete next.server_id
                delete next.capacity_nodes
                return next
              })
            }}
            options={serverPickOptions(servers.data ?? [])}
          />
          {serverId ? (
            <p className={css.faint}>
              这台服务器：<Region code={selectedServer?.region_code} city={selectedServer?.city} /> · 这个节点：
              <Region code={node.region_code} city={node.city} />
            </p>
          ) : null}
          <Input
            label="端口"
            mono
            inputMode="numeric"
            value={port}
            error={errors.server_port}
            hint={serverId ? portHint(usedPorts(serverId, nodeList, node.id)) : '同一台服务器上端口先到先得'}
            disabled={bind.isPending}
            onChange={(e) => {
              setPortManual(true)
              setPort(e.target.value)
              setErrors((er) => {
                const next = { ...er }
                delete next.server_port
                return next
              })
            }}
          />
          <div className={x.editModalActions}>
            <Button size="dialog" variant="text" disabled={bind.isPending} onClick={() => setBindOpen(false)}>
              取消
            </Button>
            <Button size="dialog" variant="primary" busy={bind.isPending} onClick={submitBind}>
              绑定
            </Button>
          </div>
        </div>
      </Modal>
    </>
  )
}

/** 「身份与操作」页签：所在服务器、吊销、删除（退役 11-28 起不再单独给入口，删除一步到位） */
export function NodeOps({ node }: { node: NodeRow }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const unbindIntent = useIntentKey()
  const [confirm, setConfirm] = useState<Pending>(null)
  const retired = node.serving_status === 'retired'
  // 吊销的是整台服务器的身份：文案按列表里同一台服务器上的节点写明影响范围
  const allNodes = useNodes()
  const scope = revokeScope(node, allNodes.data?.nodes)
  const onlineNow = node.serving_status === 'active' && node.online_users > 0 ? `现在有 ${node.online_users} 人在线，会立刻断开。` : ''

  const revoke = useMutation({
    mutationFn: () => api.post(`v1/nodes/${node.id}/revoke-identity`, okResponse),
    onSuccess: () => {
      toast(scope.doneToast)
      void invalidate()
    },
    onError: (e) => fail(e),
  })

  const unbind = useMutation({
    mutationFn: () => {
      const body = { row_version: node.row_version }
      return api.post(`v1/nodes/${node.id}/unbind`, adminNodeSchema, { body, idempotencyKey: unbindIntent.keyFor([node.id, body]) })
    },
    onSuccess: () => {
      unbindIntent.reset()
      toast('已解绑：节点已隐藏，端口已释放')
      void invalidate()
    },
    onError: (e) => {
      fail(e, { intent: unbindIntent })
      void invalidate()
    },
  })

  return (
    <div className={css.stack}>
      {retired ? (
        <Callout>这个节点已下线（所在服务器删除时转入）：不能再显示，只保留历史流量与审计记录，可以直接删除。</Callout>
      ) : (
        <>
          <NodeServerBinding node={node} onUnbindRequest={() => setConfirm('unbind')} unbindBusy={unbind.isPending} />
          {/* 接入身份是服务器级的，没绑服务器就没有可吊销的（后端也回 409） */}
          {node.server_id != null && (
            <DangerRow
              title={scope.title}
              description={scope.description}
              actionLabel={scope.title}
              busy={revoke.isPending}
              onAction={() => setConfirm('revoke')}
            />
          )}
        </>
      )}
      <DangerRow
        title="删除节点"
        description="从列表移除；正在显示的会立刻从订阅消失。历史流量与审计保留，删除后不能恢复。"
        actionLabel="删除"
        onAction={() => setConfirm('delete')}
      />

      <ConfirmModal
        open={confirm === 'revoke'}
        title={scope.confirmTitle}
        body={scope.confirmBody}
        confirmLabel="吊销服务器身份"
        tone="danger"
        onConfirm={() => {
          setConfirm(null)
          revoke.mutate()
        }}
        onCancel={() => setConfirm(null)}
      />
      <NodeDeleteConfirm node={confirm === 'delete' ? node : null} onClose={() => setConfirm(null)} onDeleted={() => navigate('/nodes/nodes')} />
      <ConfirmModal
        open={confirm === 'unbind'}
        tone="danger"
        title={`解绑「${node.name}」的服务器？`}
        body={`解绑后节点随即隐藏、从用户订阅里消失，这台服务器不再运行它，端口随之释放。${onlineNow}协议配置、权限组与路由都保留，之后可以再绑定到任意服务器。`}
        confirmLabel="解绑"
        onConfirm={() => {
          setConfirm(null)
          unbind.mutate()
        }}
        onCancel={() => setConfirm(null)}
      />
    </div>
  )
}

/**
 * 删除节点的确认框：详情「身份与操作」和列表行「⋯」共用（对比实验 P4：Xboard 行菜单直接删，3 次点击）。
 * 删除照 Xboard 一步到位（用户 2026-11-28 定）：在役的也能直接删，后端在同一事务里先退役再软删
 */
export function NodeDeleteConfirm({ node, onClose, onDeleted }: { node: NodeRow | null; onClose: () => void; onDeleted?: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const intent = useIntentKey()
  const remove = useMutation({
    mutationFn: (n: NodeRow) => {
      const body = { row_version: n.row_version }
      return api.delete(`v1/nodes/${n.id}`, deletedResponse, { body, idempotencyKey: intent.keyFor([n.id, body]) }).then(() => n)
    },
    onSuccess: (n) => {
      intent.reset()
      toast(`已删除「${n.name}」：不再下发，历史流量与审计保留`)
      void invalidate()
      onDeleted?.()
    },
    onError: (e) => {
      fail(e, { intent })
      void invalidate()
    },
  })
  const onlineNow = node && node.serving_status === 'active' && node.online_users > 0 ? `现在有 ${node.online_users} 人在线，会立刻断开。` : ''
  return (
    <ConfirmModal
      open={node !== null}
      title={`删除「${node?.name ?? ''}」？`}
      body={
        node?.serving_status === 'active'
          ? `节点正在服务：删除后立即从用户订阅里消失，节点端停止这条线路。${onlineNow}历史流量与审计保留，不能恢复。只是暂时不用的话，关掉列表里的「显示」开关就行。`
          : '删除后从节点列表移除，不能恢复；历史流量与审计保留。'
      }
      confirmLabel="删除"
      tone="danger"
      onConfirm={async () => {
        if (node) await remove.mutateAsync(node).catch(() => undefined)
        onClose()
      }}
      onCancel={onClose}
    />
  )
}
