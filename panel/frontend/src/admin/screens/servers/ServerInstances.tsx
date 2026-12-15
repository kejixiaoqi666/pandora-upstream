import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { Button, ConfirmModal, QueryView, Time } from '../../../ui'
import { Row, RowList, SectionTitle, StatusDot, useNow } from '../../kit'
import { InstallModal } from './InstallModal'
import { groupHealthLines, instancePreflightLine, instanceUpgradeConfirmBody, instanceUpgradeOffer, lastUpgradeLine, type GroupHealthLine } from './upgrade'
import { instanceNodesLabel, missingCapabilities, transportLabel } from './logic'
import { heartbeatLabel } from '../nodes/logic'
import css from '../nodes/nodes.module.css'
import { useServerInstances } from '../nodes/queries'
import type { Server, ServerInstance } from './schemas'
import { useIssueServerToken, useRevokeInstance, useUpgradeInstance, type InstallSecret } from './server-actions'

/** 一台机器的显示名：主机名优先，没有就用接入地址 */
const instanceLabel = (i: ServerInstance): string => i.hostname || i.remote_ip || (i.main ? '主机器' : '新机器')

function instanceMeta(i: ServerInstance): string {
  const via = transportLabel(i.transport)
  const addr = i.remote_ip && i.remote_via_cdn ? `${i.remote_ip}（经 CDN，不是机器地址）` : i.remote_ip
  const parts = [addr, [i.os, i.arch].filter(Boolean).join(' '), i.version, via ? `经 ${via}` : ''].filter(Boolean)
  if (i.online && i.configured_transports.length > 0) parts.push(i.configured_transports.length > 1 ? '备用通道已配置' : '仅 gRPC')
  return parts.join(' · ') || '还没有上报信息'
}

function instanceState(i: ServerInstance): { tone: 'ok' | 'bad' | 'off'; label: string } {
  if (i.identity_status === 'revoked') return { tone: 'bad', label: '已吊销' }
  if (i.identity_status !== 'active') return { tone: 'off', label: '未接入' }
  return i.online ? { tone: 'ok', label: '在线' } : { tone: 'off', label: '离线' }
}

/** 一台在线机器缺了哪些可选能力：逐项写原因与影响（折叠，键盘可展开）；全部支持只写一句 */
function InstanceCapabilities({ missing }: { missing: ServerInstance['capabilities'] }) {
  if (missing.length === 0) return <div>可选能力全部支持</div>
  return (
    <details className={css.caps}>
      <summary>
        缺 {missing.length} 项能力：{missing.map((c) => c.label).join('、')}
      </summary>
      <ul>
        {missing.map((c) => (
          <li key={c.code}>
            <b>{c.label}</b>：{c.reason}
          </li>
        ))}
      </ul>
    </details>
  )
}

/** 出站组健康：全部正常只写一句；有成员不通时展开写明哪个组的哪个成员被跳过（流量改走组里别的成员） */
function InstanceGroups({ lines }: { lines: GroupHealthLine[] }) {
  const down = lines.reduce((n, l) => n + l.down, 0)
  if (down === 0) return <div>出站组 {lines.length} 个，成员全部正常</div>
  return (
    <details className={css.caps} open>
      <summary>出站组有 {down} 个成员不通，正被跳过</summary>
      <ul>
        {lines.map((l) => (
          <li key={l.group}>
            <b>{l.group}</b>：{l.members.map((m) => (m.up ? m.member : `${m.member}（不通）`)).join('、')}
          </li>
        ))}
      </ul>
    </details>
  )
}

/** 机器行的附加行：节点汇总与证书到期一行、这台机器最近一次在线升级（升级按机器下发，成功超过 24 小时不写），
 * 下面是升级自检、能力清单与出站组健康；离线机器不写这三样 */
function instanceExtra(i: ServerInstance, now: Date) {
  const info = [
    i.online ? instanceNodesLabel(i.nodes) : '',
    i.identity_status === 'active' && i.identity_expires_at ? `证书到期 ${formatDateTime(i.identity_expires_at)}` : '',
  ]
    .filter(Boolean)
    .join(' · ')
  const upgrade = lastUpgradeLine(i, now)
  const preflight = instancePreflightLine(i)
  const checkedAt = i.upgrade.preflight?.checked_at
  const missing = missingCapabilities(i)
  const groups = groupHealthLines(i)
  if (!info && !upgrade && !preflight && missing === null && groups.length === 0) return undefined
  return (
    <>
      {info ? <div>{info}</div> : null}
      {upgrade ? <div>{upgrade.text}</div> : null}
      {preflight ? (
        <div>
          {checkedAt ? <><Time at={checkedAt} now={now} />自检：</> : null}
          {preflight}
        </div>
      ) : null}
      {missing !== null ? <InstanceCapabilities missing={missing} /> : null}
      {groups.length > 0 ? <InstanceGroups lines={groups} /> : null}
    </>
  )
}

/** 服务器详情里的「机器」：同一份配置接入的多台真实机器，能加一台、能单台升级、能单台吊销；用哪台由 DNS 决定，面板不管 */
export function ServerInstances({ server: s }: { server: Pick<Server, 'id' | 'name' | 'status'> }) {
  const [install, setInstall] = useState<InstallSecret | null>(null)
  const [revoking, setRevoking] = useState<ServerInstance | null>(null)
  const [upgrading, setUpgrading] = useState<{ instance: ServerInstance; version: string } | null>(null)
  const [showRevoked, setShowRevoked] = useState(false)
  const query = useServerInstances(s.id)
  const now = useNow()
  const token = useIssueServerToken(setInstall)
  const revoke = useRevokeInstance()
  const upgrade = useUpgradeInstance()
  const retired = s.status === 'retired'

  return (
    <>
      <SectionTitle
        hint={query.data ? `${query.data.filter((i) => i.online).length} 台在线 / 共 ${query.data.filter((i) => i.identity_status !== 'revoked').length} 台` : undefined}
      >
        机器
      </SectionTitle>
      <QueryView query={query} rows={2} isEmpty={(list) => list.length === 0} empty={<div className={css.faint}>还没有机器接入</div>}>
        {(all) => {
          // 已吊销的机器（多半是轮换掉的旧 VPS）默认折叠，点开才看
          const revokedCount = all.filter((i) => i.identity_status === 'revoked').length
          const list = showRevoked ? all : all.filter((i) => i.identity_status !== 'revoked')
          return (
          <>
          <RowList label="这台服务器上接入的机器">
            {list.map((i) => {
              const state = instanceState(i)
              const offer = instanceUpgradeOffer(i)
              return (
                <Row
                  key={i.id}
                  title={
                    <>
                      {instanceLabel(i)}
                      {i.main ? '（主）' : ''}
                    </>
                  }
                  meta={`${instanceMeta(i)} · 心跳 ${heartbeatLabel(i.last_heartbeat_at)}`}
                  extra={instanceExtra(i, now)}
                  value={<StatusDot tone={state.tone}>{state.label}</StatusDot>}
                  actions={
                    i.identity_status === 'active' ? (
                      <>
                        {offer ? (
                          <Button size="sm" disabled={upgrade.isPending} onClick={() => setUpgrading({ instance: i, version: offer })}>
                            升级到 {offer}
                          </Button>
                        ) : null}
                        <Button size="sm" variant="danger" disabled={revoke.isPending} onClick={() => setRevoking(i)}>
                          吊销
                        </Button>
                      </>
                    ) : undefined
                  }
                />
              )
            })}
          </RowList>
          {revokedCount > 0 && (
            <Button size="sm" variant="text" onClick={() => setShowRevoked(!showRevoked)}>
              {showRevoked ? '收起已吊销的机器' : `已吊销 ${revokedCount} 台（点开查看）`}
            </Button>
          )}
          </>
          )
        }}
      </QueryView>
      {!retired && (
        <div>
          <Button
            variant="secondary"
            busy={token.isPending && token.variables?.id === s.id}
            onClick={() => token.mutate({ id: s.id, name: s.name, join: true })}
          >
            加一台机器
          </Button>
          <div className={css.faint}>新机器用同一份配置接入同一个服务器，用哪台由 DNS 或转发面板决定。「安装令牌」重新接入只换主机器的证书，不影响已加入的机器；怀疑私钥泄露请逐台吊销。</div>
        </div>
      )}

      {install ? <InstallModal secret={install} onClose={() => setInstall(null)} /> : null}
      <ConfirmModal
        open={upgrading !== null}
        title={upgrading ? `升级机器「${instanceLabel(upgrading.instance)}」？` : ''}
        body={upgrading ? instanceUpgradeConfirmBody(upgrading.version) : ''}
        confirmLabel="开始升级"
        tone="danger"
        onConfirm={() => {
          const target = upgrading
          setUpgrading(null)
          if (target) upgrade.mutate({ serverId: s.id, instanceId: target.instance.id, label: instanceLabel(target.instance) })
        }}
        onCancel={() => setUpgrading(null)}
      />
      <ConfirmModal
        open={revoking !== null}
        title={revoking ? `吊销机器「${instanceLabel(revoking)}」？` : ''}
        body="吊销后这台机器的接入证书立即作废并断开连接，需要重新用「加一台机器」装回；服务器上的其他机器不受影响。"
        confirmLabel="吊销"
        tone="danger"
        onConfirm={() => {
          const target = revoking
          setRevoking(null)
          if (target) revoke.mutate({ serverId: s.id, instanceId: target.id, label: instanceLabel(target) })
        }}
        onCancel={() => setRevoking(null)}
      />
    </>
  )
}
