import { useMemo, useState } from 'react'
import { Button, Checkbox, HoldButton, Modal, Select } from '../../../ui'
import { Callout } from '../../kit'
import css from '../nodes/nodes.module.css'
import { serverPublicIp } from './logic'
import {
  PROXY_ROTATION_DEFAULT_GRACE,
  PROXY_ROTATION_GRACE_OPTIONS,
  PROXY_ROTATION_MAX_SERVERS,
  proxyRotationGraceHint,
  proxyRotationPreview,
} from './proxy-rotation'
import type { Server } from './schemas'
import { useProxyRotationPreview, useRotateProxyIdentities } from './server-actions'

/** 按服务器换代理身份：选涉事服务器（servers 多于一台时可多选）与旧凭据宽限，先看预览再长按确认 */
export function ServerProxyRotateModal({ servers, initial, onClose }: {
  servers: readonly Server[]
  initial: string
  onClose: () => void
}) {
  const [picked, setPicked] = useState<ReadonlySet<string>>(() => new Set([initial]))
  const [grace, setGrace] = useState<string>(PROXY_ROTATION_DEFAULT_GRACE)
  const ids = useMemo(() => servers.filter((s) => picked.has(s.id)).map((s) => s.id), [servers, picked])
  const preview = useProxyRotationPreview(ids)
  const rotate = useRotateProxyIdentities(onClose)
  const hours = Number(grace)
  const full = ids.length >= PROXY_ROTATION_MAX_SERVERS

  const toggle = (id: string, on: boolean) =>
    setPicked((old) => {
      const next = new Set(old)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })

  return (
    <Modal open onClose={onClose} size="md" title="换代理身份" dismissible={!rotate.isPending}>
      <div className={css.stack}>
        <div className={css.faint}>
          给可能在所选服务器名单上的订阅换代理身份，订阅链接不变；没刷新订阅的客户端在宽限过后断开。
        </div>
        {servers.length > 1 ? (
          <div>
            <div className={css.sectionTitle}>涉事服务器（{ids.length} / {PROXY_ROTATION_MAX_SERVERS}）</div>
            {servers.map((s) => {
              const ip = serverPublicIp(s)
              const on = picked.has(s.id)
              return (
                <Checkbox
                  key={s.id}
                  checked={on}
                  disabled={rotate.isPending || (!on && full)}
                  label={ip ? `${s.name}（${ip}）` : s.name}
                  onChange={(e) => toggle(s.id, e.target.checked)}
                />
              )
            })}
          </div>
        ) : null}
        <Select
          label="旧代理身份的宽限"
          options={PROXY_ROTATION_GRACE_OPTIONS}
          value={grace}
          disabled={rotate.isPending}
          hint={proxyRotationGraceHint(hours)}
          onChange={(e) => setGrace(e.target.value)}
        />
        {ids.length === 0 ? (
          <div className={css.error}>至少选一台服务器。</div>
        ) : preview.isError ? (
          <div className={css.error}>没算出要换几份订阅，请稍后再试。</div>
        ) : preview.data ? (
          <Callout>{proxyRotationPreview(preview.data)}</Callout>
        ) : (
          <div className={css.faint}>正在统计要换的订阅…</div>
        )}
        <div className={css.formActions}>
          <Button size="dialog" variant="text" disabled={rotate.isPending} onClick={onClose}>取消</Button>
          <HoldButton
            size="dialog"
            variant="primary"
            busy={rotate.isPending}
            disabled={ids.length === 0 || !preview.data || preview.data.subscriptions === 0}
            onConfirm={() => rotate.mutateAsync({ serverIds: ids, graceHours: hours }).then(() => undefined)}
          >
            按住换代理身份
          </HoldButton>
        </div>
      </div>
    </Modal>
  )
}
