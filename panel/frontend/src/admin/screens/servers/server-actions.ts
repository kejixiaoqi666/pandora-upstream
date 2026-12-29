import { useMutation, useQuery } from '@tanstack/react-query'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { useToast } from '../../../ui'
import { instanceUpgradeToast, upgradeResultToast } from './upgrade'
import { proxyRotationToast } from './proxy-rotation'
import { useFailure, useIntentKey, useInvalidateNodes } from '../nodes/queries'
import {
  bootstrapTokenResponse,
  proxyRotationResponse,
  serverCutoverResponse,
  serverDeleted,
  serverSchema,
  serverUpgradeResponse,
  type Server,
  type ServerStatus,
} from './schemas'
import { okResponse } from '../nodes/schemas'

export interface InstallSecret {
  serverId: string
  title: string
  /** 加一台机器（不是接入或重新接入主机器） */
  join: boolean
  command: string
  expiresAt: string
}

/** 签发服务器安装令牌；成功交给 onIssued 展示（令牌只此一次可见），失败默认 Toast */
export function useIssueServerToken(onIssued: (secret: InstallSecret) => void) {
  const api = useApi()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (s: Pick<Server, 'id' | 'name'> & { join?: boolean }) =>
      api.post(`v1/servers/${s.id}/bootstrap-token`, bootstrapTokenResponse, { body: { ttl_minutes: 30, ...(s.join ? { join: true } : {}) }, idempotencyKey: intent.keyFor([s.id, s.join ? 'join' : 'bootstrap']) }).then((r) => ({ r, s })),
    onSuccess: ({ r, s }) => {
      intent.reset()
      void invalidate()
      onIssued({ serverId: s.id, title: s.join ? `给 ${s.name} 加一台机器` : `接入 ${s.name}`, join: s.join === true, command: r.install_command, expiresAt: r.expires_at })
    },
    onError: (error) => fail(error, { intent }),
  })
}

/** 改服务器状态（合法边由后端裁决，409 文案直接可读）；版本冲突时刷新到最新 */
export function useSetServerStatus(onDone?: (s: Server) => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: ({ server, to, reason, done }: { server: Pick<Server, 'id' | 'row_version'>; to: ServerStatus; reason?: string; done: string }) =>
      api.post(`v1/servers/${server.id}/status`, serverSchema, { body: { status: to, row_version: server.row_version, ...(reason?.trim() ? { reason: reason.trim() } : {}) } }).then((s) => ({ s, done })),
    onSuccess: ({ s, done }) => {
      toast(done)
      void invalidate()
      onDone?.(s)
    },
    onError: (error) => {
      fail(error)
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 吊销服务器下的一台机器（只断这一台，别的机器照旧） */
export function useRevokeInstance(onDone?: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (v: { serverId: string; instanceId: string; label: string }) =>
      api.post(`v1/servers/${v.serverId}/instances/${v.instanceId}/revoke`, okResponse).then(() => v),
    onSuccess: (v) => {
      toast(`已吊销机器 ${v.label}`)
      void invalidate()
      onDone?.()
    },
    onError: (error) => {
      fail(error)
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 原子切换所选节点的对外地址，可同时吊销勾选的旧机器；成功只代表数据库已提交，真实客户端验收仍由运维完成。原因选填、界面不填，不带 reason。 */
export function useCutoverServer(onDone?: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (v: {
      server: Pick<Server, 'id' | 'row_version'>
      targetInstanceId: string
      nodes: Array<{ id: string; row_version: number; from_host: string; to_host: string }>
      revokeInstanceIds: string[]
    }) => api.post(`v1/servers/${v.server.id}/cutover`, serverCutoverResponse, {
      body: {
        row_version: v.server.row_version,
        target_instance_id: v.targetInstanceId,
        nodes: v.nodes,
        revoke_instance_ids: v.revokeInstanceIds,
      },
      idempotencyKey: intent.keyFor([v.server.id, v.server.row_version, v.targetInstanceId, v.nodes, v.revokeInstanceIds]),
    }),
    onSuccess: (r) => {
      intent.reset()
      toast(r.revoked_instance_ids.length > 0
        ? `已切换 ${r.updated} 个节点地址，并吊销 ${r.revoked_instance_ids.length} 台旧机器的接入身份；请立即用真实客户端验收`
        : `已切换 ${r.updated} 个节点地址；请立即用真实客户端验收，验收前不要吊销旧机器`)
      void invalidate()
      onDone?.()
    },
    onError: (error) => {
      fail(error, { intent })
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 一键删除服务器（照 Xboard）：名下节点一起处理，在役的退役、其余解绑；DELETE 必须带 { row_version }。 */
export function useDeleteServer(onDeleted?: (s: Pick<Server, 'id' | 'name'>) => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (s: Pick<Server, 'id' | 'row_version' | 'name'>) => api.delete(`v1/servers/${s.id}`, serverDeleted, { body: { row_version: s.row_version } }).then(() => s),
    onSuccess: (s) => {
      toast(`服务器 ${s.name} 已删除`)
      void invalidate()
      onDeleted?.(s)
    },
    onError: (error) => {
      fail(error)
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 批量在线升级：带幂等键；结果逐台，没发起的原因在 toast 里列出；409 是发布包不能在线升级，文案原样显示 */
export function useUpgradeServers(onDone?: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (list: readonly Pick<Server, 'id' | 'name'>[]) => {
      const ids = list.map((s) => s.id)
      return api
        .post('v1/servers/upgrade', serverUpgradeResponse, { body: { server_ids: ids }, idempotencyKey: intent.keyFor([...ids].sort()) })
        .then((r) => ({ r, names: new Map(list.map((s) => [s.id, s.name])) }))
    },
    onSuccess: ({ r, names }) => {
      intent.reset()
      const t = upgradeResultToast(r, names)
      toast(t.text, t.tone === 'danger' ? 'danger' : undefined)
      void invalidate()
      onDone?.()
    },
    onError: (error) => {
      fail(error, { intent })
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 单台机器在线升级（后台机器列表的「升级」）：只给这台机器下发，同一服务器下别的机器不动；带幂等键，结果 toast */
export function useUpgradeInstance() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (v: { serverId: string; instanceId: string; label: string }) =>
      api
        .post('v1/servers/upgrade', serverUpgradeResponse, {
          body: { server_ids: [v.serverId], instance_ids: [v.instanceId] },
          idempotencyKey: intent.keyFor([v.serverId, v.instanceId]),
        })
        .then((r) => ({ r, v })),
    onSuccess: ({ r, v }) => {
      intent.reset()
      const t = instanceUpgradeToast(r, v.label)
      toast(t.text, t.tone === 'danger' ? 'danger' : undefined)
      void invalidate()
    },
    onError: (error) => {
      fail(error, { intent })
      if (isApiError(error, 'conflict')) void invalidate()
    },
  })
}

/** 按服务器换代理身份的预览（dry_run：只数要换几份，人数与宽限无关） */
export function useProxyRotationPreview(serverIds: readonly string[]) {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'servers', 'proxy-rotation-preview', serverIds],
    enabled: serverIds.length > 0,
    queryFn: () => api.post('v1/servers/rotate-proxy-identities', proxyRotationResponse, { body: { server_ids: serverIds, dry_run: true } }),
  })
}

/** 按服务器换代理身份（节点机疑似泄露名单时）；graceHours 是旧凭据在没选的服务器上再放行的小时数，0 = 全部随即失效 */
export function useRotateProxyIdentities(onDone: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  return useMutation({
    mutationFn: (v: { serverIds: readonly string[]; graceHours: number }) =>
      api.post('v1/servers/rotate-proxy-identities', proxyRotationResponse, {
        body: { server_ids: [...v.serverIds], grace_hours: v.graceHours },
      }),
    onSuccess: (r) => {
      toast(proxyRotationToast(r))
      void invalidate()
      onDone()
    },
    onError: (error) => fail(error),
  })
}
