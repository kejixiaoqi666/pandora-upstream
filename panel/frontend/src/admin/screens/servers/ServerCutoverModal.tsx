import { useMemo, useState } from 'react'
import { Button, Checkbox, EmptyValue, HoldButton, Input, Modal, QueryView, Reveal, Select } from '../../../ui'
import { missingCapabilities } from './logic'
import css from '../nodes/nodes.module.css'
import cutoverCss from './ServerCutoverModal.module.css'
import { useServerInstances } from '../nodes/queries'
import {
  cutoverDraftErrors, cutoverMachineName, cutoverNodeDrafts, cutoverRequestNodes, cutoverRevokeCandidates,
  cutoverRevokeIds, cutoverTargetBlock, cutoverTargetLabel, type CutoverNodeDraft,
} from './server-cutover'
import type { NodeRow } from '../nodes/schemas'
import type { Server } from './schemas'
import { useCutoverServer } from './server-actions'

export function ServerCutoverModal({ server, nodes, onClose }: {
  server: Server
  nodes: readonly NodeRow[]
  onClose: () => void
}) {
  const instances = useServerInstances(server.id)
  const [targetId, setTargetId] = useState('')
  const [reason, setReason] = useState('')
  const [drafts, setDrafts] = useState(() => cutoverNodeDrafts(nodes, server.id, ''))
  const [errors, setErrors] = useState<Record<string, string>>({})
  // 管理员勾的吊销（机器 id → 勾没勾）；默认都不勾
  const [revokeChecked, setRevokeChecked] = useState<Record<string, boolean>>({})
  const cutover = useCutoverServer(() => onClose())
  const target = instances.data?.find((i) => i.id === targetId) ?? null
  const revokeCandidates = cutoverRevokeCandidates(instances.data ?? [], targetId)
  const revokeIds = cutoverRevokeIds(revokeCandidates, revokeChecked)

  const options = useMemo(() => (instances.data ?? []).map((i) => ({
    value: i.id,
    label: cutoverTargetLabel(i),
    disabled: cutoverTargetBlock(i) !== null,
  })), [instances.data])

  const chooseTarget = (id: string) => {
    const picked = instances.data?.find((i) => i.id === id) ?? null
    setTargetId(id)
    setErrors({})
    // 经 CDN 接入时记下的是 CDN 边缘的地址，不拿来预填
    if (picked?.remote_ip && !picked.remote_via_cdn) setDrafts((old) => old.map((n) => ({ ...n, to_host: picked.remote_ip })))
  }

  // 长按确认：校验不过或请求失败都抛出，让按钮复原可以再按
  const submit = async () => {
    // 没选机器时节点表还没出来，只报这一条
    const found: Record<string, string> = targetId ? cutoverDraftErrors(drafts) : { target_instance_id: '先选目标机器' }
    setErrors(found)
    if (Object.keys(found).length > 0) throw new Error('cutover form invalid')
    await cutover.mutateAsync({
      server,
      targetInstanceId: targetId,
      reason,
      nodes: cutoverRequestNodes(drafts),
      revokeInstanceIds: revokeIds,
    })
  }

  const setDraft = (id: string, patch: Partial<CutoverNodeDraft>) => {
    setDrafts((old) => old.map((n) => (n.id === id ? { ...n, ...patch } : n)))
    setErrors((old) => ({ ...old, [id]: '', nodes: '' }))
  }
  const missing = target ? (missingCapabilities(target)?.length ?? 0) : 0

  return (
    <Modal
      open
      onClose={onClose}
      size="lg"
      divided
      title={`更换机器 · ${server.name}`}
      subtitle="把节点的对外地址切到新机器；旧机器照常运行，不行可以切回来"
      dismissible={!cutover.isPending}
      actions={
        <>
          <Button size="dialog" variant="text" disabled={cutover.isPending} onClick={onClose}>取消</Button>
          <HoldButton size="dialog" variant="primary" busy={cutover.isPending} onConfirm={submit}>按住切换地址</HoldButton>
        </>
      }
    >
      <div className={cutoverCss.cutoverForm}>
        <QueryView query={instances} rows={2} isEmpty={(list) => list.length === 0} empty={<div className={css.error}>还没有机器接入，请先点「加一台机器」。</div>}>
          {() => (
            <Select
              label="目标机器"
              placeholder="选择在线且配置已应用的机器"
              options={options}
              value={targetId}
              error={errors.target_instance_id}
              disabled={cutover.isPending}
              onChange={(e) => chooseTarget(e.target.value)}
            />
          )}
        </QueryView>
        {missing > 0 ? <div className={css.trafficWarn}>这台机器缺 {missing} 项可选能力，所选节点用得到时会切换失败</div> : null}

        {/* 选了机器才知道新地址填什么 */}
        <div className={cutoverCss.cutoverRest}>
          <Reveal open={target !== null && target !== undefined} className={cutoverCss.cutoverBody}>
            <div>
              <div className={cutoverCss.cutoverRow} aria-hidden="true">
                <span className={css.faint}>切换哪些节点</span>
                <span className={css.faint}>现在的地址</span>
                <span className={css.faint}>新地址（IP 或域名）</span>
              </div>
              {drafts.map((n) => (
                <div key={n.id} className={cutoverCss.cutoverRow}>
                  <Checkbox checked={n.selected} disabled={cutover.isPending} label={n.name} onChange={(e) => setDraft(n.id, { selected: e.target.checked })} />
                  <span className={`${css.mono} ${css.muted} ${css.breakAll}`}><span className="m-only-inline">现在 </span>{n.from_host || <EmptyValue />}</span>
                  <Input
                    aria-label={`${n.name} 的新地址`}
                    size="sm"
                    mono
                    value={n.to_host}
                    disabled={!n.selected || cutover.isPending}
                    error={errors[n.id]}
                    onChange={(e) => setDraft(n.id, { to_host: e.target.value })}
                  />
                </div>
              ))}
              <Reveal open={!!errors.nodes} className={css.error}>
                {errors.nodes}
              </Reveal>
            </div>
            {revokeCandidates.length > 0 ? (
              <div className={css.stack}>
                <div>
                  <div className={css.sectionTitle}>切换后吊销旧机器</div>
                  <div className={css.faint}>吊销后上面的节点立即断开、不能恢复；想留着切回来就别勾</div>
                </div>
                {revokeCandidates.map((i) => (
                  <Checkbox
                    key={i.id}
                    checked={revokeIds.includes(i.id)}
                    disabled={cutover.isPending}
                    label={cutoverMachineName(i)}
                    onChange={(e) => setRevokeChecked((old) => ({ ...old, [i.id]: e.target.checked }))}
                  />
                ))}
              </div>
            ) : null}
            <div className={cutoverCss.cutoverWarning}>
              {revokeIds.length > 0
                ? '切换后马上用真实客户端连一次。勾选的旧机器会立即断开，连不上时不能再切回它。'
                : '切换后马上用真实客户端连一次；连不上就重新打开这里，把地址切回旧值。'}
            </div>
            <Input label="原因（选填）" maxLength={500} value={reason} disabled={cutover.isPending} onChange={(e) => setReason(e.target.value)} />
          </Reveal>
        </div>
      </div>
    </Modal>
  )
}
