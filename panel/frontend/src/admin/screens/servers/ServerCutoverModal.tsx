import { useMemo, useState } from 'react'
import { Button, Checkbox, HoldButton, Input, Modal, QueryView, Select, TextArea } from '../../../ui'
import { missingCapabilities } from './logic'
import css from '../nodes/nodes.module.css'
import cutoverCss from './ServerCutoverModal.module.css'
import { useServerInstances } from '../nodes/queries'
import {
  cutoverDraftErrors, cutoverMachineName, cutoverNodeDrafts, cutoverRequestNodes, cutoverRevokeCandidates,
  cutoverRevokeIds, cutoverTargetBlock, cutoverTargetLabel,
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
    // 经 CDN 接入时记下的是 CDN 边缘的地址，不拿来预填
    if (picked?.remote_ip && !picked.remote_via_cdn) setDrafts((old) => old.map((n) => ({ ...n, to_host: picked.remote_ip })))
  }

  // 长按确认：校验不过或请求失败都抛出，让按钮复原可以再按
  const submit = async () => {
    const found = cutoverDraftErrors(drafts)
    if (!targetId) found.target_instance_id = '必须选择已准备的目标机器'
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

  return (
    <Modal open onClose={onClose} size="lg" title={`更换机器 · ${server.name}`} dismissible={!cutover.isPending}>
      <div className={cutoverCss.cutoverForm}>
        <div className={css.faint}>先让新旧机器并行。这里一次切换所选节点的对外地址；提交只表示地址已切换，不表示真实客户端已经验收。</div>
        <QueryView query={instances} rows={2} isEmpty={(list) => list.length === 0} empty={<div className={css.error}>还没有机器接入，请先点“加一台机器”。</div>}>
          {() => (
            <>
              <Select
                label="目标机器"
                placeholder="选择在线且配置已应用的机器"
                options={options}
                value={targetId}
                error={errors.target_instance_id}
                disabled={cutover.isPending}
                onChange={(e) => chooseTarget(e.target.value)}
              />
              {target ? (
                <div className={cutoverCss.cutoverTargetFacts}>
                  <span>配置 {target.nodes.config_current}/{target.nodes.expected}</span>
                  <span>运行 {target.nodes.running}/{target.nodes.expected}</span>
                  <span>{missingCapabilities(target)?.length ? `缺 ${missingCapabilities(target)!.length} 项可选能力，提交时按所选节点复核` : '能力清单无已知缺项'}</span>
                </div>
              ) : null}
            </>
          )}
        </QueryView>

        <div>
          <div className={css.sectionTitle}>切换节点</div>
          <div className={css.faint}>默认选择在役节点；停用节点可按需勾选。新地址可改成真实入口域名，不必等于机器上报 IP。</div>
        </div>
        {errors.nodes ? <div className={css.error}>{errors.nodes}</div> : null}
        <div className={cutoverCss.cutoverNodes}>
          {drafts.map((n, index) => (
            <div key={n.id} className={cutoverCss.cutoverNode}>
              <Checkbox
                checked={n.selected}
                disabled={cutover.isPending}
                label={n.name}
                onChange={(e) => setDrafts((old) => old.map((x, j) => j === index ? { ...x, selected: e.target.checked } : x))}
              />
              <div className={cutoverCss.cutoverHosts}>
                <Input label="当前地址" mono value={n.from_host} disabled />
                <Input
                  label="新地址"
                  mono
                  value={n.to_host}
                  disabled={!n.selected || cutover.isPending}
                  error={errors[n.id]}
                  onChange={(e) => setDrafts((old) => old.map((x, j) => j === index ? { ...x, to_host: e.target.value } : x))}
                />
              </div>
            </div>
          ))}
        </div>
        {revokeCandidates.length > 0 ? (
          <div>
            <div className={css.sectionTitle}>旧机器</div>
            <div className={css.faint}>切换后吊销这台机器的接入身份（它上面的节点会立即断开，验收前想留着回滚就别勾）</div>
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
        <TextArea label="原因（选填）" rows={2} value={reason} disabled={cutover.isPending} hint="最多 500 个字符，写入审计记录。" onChange={(e) => setReason(e.target.value)} />
        <div className={cutoverCss.cutoverWarning}>
          {revokeIds.length > 0
            ? '切换后请立即用真实客户端验收。勾选的旧机器会立即断开，验收失败时不能再把地址切回它。'
            : '切换后请立即用真实客户端验收。验收前不要吊销旧机器；失败时重新打开本向导，把地址切回旧值。'}
        </div>
        <div className={css.formActions}>
          <Button size="dialog" variant="text" disabled={cutover.isPending} onClick={onClose}>取消</Button>
          <HoldButton size="dialog" variant="primary" busy={cutover.isPending} onConfirm={submit}>按住切换地址</HoldButton>
        </div>
      </div>
    </Modal>
  )
}
