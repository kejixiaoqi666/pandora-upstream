import { PencilEdit01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatRegion } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, Flag, Input, Menu, Modal, Percent, QueryView, Region, SkeletonView, Tag, TextArea, Time, useToast } from '../../../ui'
import {
  CopyButton,
  DangerRow,
  DetailPage,
  Row,
  RowList,
  SectionTitle,
  SideFact,
  SideFacts,
  Status,
  type StatusTone,
  StatusBanner,
  useNow,
} from '../../kit'
import {
  meterEmptyText,
  quickToggle,
  serverStateView,
  deleteServerNotice,
  serverLink,
  serverMeters,
  serverNodeLines,
  serverPublicIp,
  serverTransportCoverage,
  transportLabel,
  type Meter,
} from './logic'
import { capacityMinimum, patchServerBody, serverFormFrom, validateServerForm, type ServerForm } from './server-form'
import { lastUpgradeDetail, upgradeBlockNote, upgradeOffer } from './upgrade'
import x from '../nodes/infra.module.css'
import { InstallModal } from './InstallModal'
import { serverBanner, SETTLED_BANNER } from './server-banner'
import { ServerCutoverModal } from './ServerCutoverModal'
import { ServerProxyRotateModal } from './ServerProxyRotateModal'
import { ServerInstances } from './ServerInstances'
import { ServerPeerLoss } from './ServerPeerLoss'
import { headStatus, lineStatus } from '../nodes/diagnose'
import { addressLabel, protocolLabel, regionLead, STATUS_TONE } from '../nodes/logic'
import { certBadge, runState } from '../nodes/runtime'
import css from '../nodes/nodes.module.css'
import { HoldBanner } from '../nodes/HoldBanner'
import { settled, useFailure, useInvalidateNodes, useNodes, useServerInstances, useServerPeerLoss, useServers } from '../nodes/queries'
import { serverSchema, type Server } from './schemas'
import type { NodeRow } from '../nodes/schemas'
import { useDeleteServer, useIssueServerToken, useSetServerStatus, type InstallSecret } from './server-actions'

// ---------------------------------------------------------------------------
// 占用条：CPU、内存、磁盘，列表与详情同一个样子
// ---------------------------------------------------------------------------
/**
 * 三项横排、每项「标签 百分比」下面一条细条，整格两行高。
 * stale：离线的机器，数是断线前最后一次上报的——退成灰色，不按高低上色，免得看着像还在跑
 */
export function Meters({ meters, stale = false }: { meters: readonly Meter[]; stale?: boolean }) {
  return (
    <div className={`${x.meters} ${stale ? x.metersStale : ''}`} title={stale ? '断线前最后一次上报' : undefined}>
      {meters.map((m) => (
        <div key={m.label} className={x.meter}>
          <span>{m.label}</span>
          <span
            className={x.meterTrack}
            role="meter"
            aria-label={m.label}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={m.percent ?? undefined}
          >
            <i
              className={`${x.meterFill} ${stale || m.level === 'normal' ? '' : x[`meter_${m.level}`]}`}
              style={{ width: `${m.percent ?? 0}%` }}
            />
          </span>
          <Percent ratio={m.percent === null ? null : m.percent / 100} />
        </div>
      ))}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 表单字段
// ---------------------------------------------------------------------------
type FieldKey = keyof ServerForm
const FIELD_META: Readonly<Record<FieldKey, { label: string; err: string; mono?: boolean; placeholder?: string; hint?: string }>> = {
  name: { label: '名称', err: 'name', mono: true, placeholder: 'hk-edge-02' },
  region: { label: '地区', err: 'region', placeholder: '如「MY 吉隆坡」或「马来西亚 吉隆坡」；留空则首次接入时按 IP 自动识别' },
  hostname: { label: '主机名', err: 'hostname', mono: true },
  ddnsHost: { label: '动态域名（DDNS）', err: 'ddns_host', mono: true, placeholder: 'home.example.com', hint: '家宽这类 IP 会变的机器填它的 DDNS 域名；防御的自家豁免按域名现解析，不再信接入时记下的旧 IP' },
  publicIpv4: { label: '公网 IPv4', err: 'public_ipv4', mono: true },
  publicIpv6: { label: '公网 IPv6', err: 'public_ipv6', mono: true },
  privateIpv4: { label: '内网 IPv4', err: 'private_ipv4', mono: true },
  architecture: { label: '架构', err: 'architecture', mono: true, placeholder: 'amd64 / arm64' },
  osName: { label: '系统', err: 'os_name' },
  capacity: { label: '容量（最多几个节点）', err: 'capacity_nodes', mono: true, hint: '草稿和停用的节点也占' },
  notes: { label: '备注（选填）', err: 'notes' },
}

export function ServerFields({
  form,
  errors,
  fields,
  disabled,
  onChange,
}: {
  form: ServerForm
  errors: Record<string, string>
  fields: readonly FieldKey[]
  disabled?: boolean
  onChange: (f: ServerForm) => void
}) {
  return (
    <div className={css.grid2}>
      {fields.map((k) => {
        const m = FIELD_META[k]
        return k === 'notes' ? (
          <TextArea
            key={k}
            label={m.label}
            rows={2}
            maxLength={2000}
            value={form[k]}
            disabled={disabled}
            error={errors[m.err]}
            hint={m.hint}
            fieldClassName={css.span2}
            onChange={(e) => onChange({ ...form, [k]: e.target.value })}
          />
        ) : (
          <Input
            key={k}
            label={m.label}
            mono={m.mono}
            inputMode={k === 'capacity' ? 'numeric' : undefined}
            placeholder={m.placeholder}
            value={form[k]}
            disabled={disabled}
            error={errors[m.err]}
            hint={m.hint}
            onChange={(e) => onChange({ ...form, [k]: e.target.value })}
          />
        )
      })}
    </div>
  )
}

/** 状态点色：在线绿、离线红、维护中橙、未接入与已退役灰（serverStateView） */
export function serverStatusTone(s: Server): StatusTone {
  const tone = serverStateView(s).tone
  if (tone === 'ok') return 'ok'
  if (tone === 'warn') return 'warn'
  if (tone === 'danger') return 'danger'
  return 'off'
}

function ServerDetailEdit({
  server,
  onCancel,
  onSaved,
}: {
  server: Server
  onCancel: () => void
  onSaved: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const [form, setForm] = useState(() => serverFormFrom(server))
  const [errors, setErrors] = useState<Record<string, string>>({})

  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) =>
      api.request(`v1/servers/${server.id}`, serverSchema, { method: 'PATCH', body }),
    onSuccess: () => {
      toast('服务器信息已保存')
      void invalidate()
      onSaved()
    },
    onError: (error) => {
      const min = isApiError(error, 'conflict') ? capacityMinimum(error.fields) : null
      if (min !== null) return setErrors({ capacity_nodes: `不能低于当前占用的 ${min} 个节点` })
      if (isApiError(error, 'conflict') && error.fields.row_version) {
        toast('服务器已被其他管理员修改，已刷新到最新', 'danger')
        void invalidate()
        return
      }
      fail(error, setErrors)
    },
  })

  const submit = () => {
    const found = validateServerForm(form)
    setErrors(found)
    if (Object.keys(found).length) return
    const body = patchServerBody(server, form)
    if (!body) return toast('没有改动')
    save.mutate(body)
  }

  return (
    <div className={css.stack}>
      <ServerFields
        form={form}
        errors={errors}
        fields={['name', 'ddnsHost', 'capacity', 'notes']}
        disabled={save.isPending}
        onChange={setForm}
      />
      <div className={x.editModalActions}>
        <Button size="dialog" variant="text" disabled={save.isPending} onClick={onCancel}>
          取消
        </Button>
        <Button size="dialog" variant="primary" busy={save.isPending} onClick={submit}>
          保存
        </Button>
      </div>
    </div>
  )
}

// ---------------------------------------------------------------------------
// 整页详情
// ---------------------------------------------------------------------------
export function ServerDetailPage({ id }: { id: string }) {
  const servers = useServers()
  const nodes = useNodes()
  const server = servers.data?.find((s) => s.id === id) ?? null
  const back = { href: href('/servers'), label: '服务器' }

  if (!server) {
    return (
      <DetailPage back={back} title="服务器详情">
        <QueryView
          query={servers}
          rows={4}
          isEmpty={(d) => !d.some((s) => s.id === id)}
          empty={<Empty title="不存在或已删除" description="这台服务器可能刚被删除，回到列表刷新看看。" />}
        >
          {() => null}
        </QueryView>
      </DetailPage>
    )
  }

  return <ServerDetailBody key={id} server={server} nodes={nodes.data?.nodes ?? []} nodesReady={settled(nodes)} back={back} />
}

/** 详情主栏的一段：段内紧、段与段之间留开 */
function Section({ title, hint, children }: { title: ReactNode; hint?: ReactNode; children: ReactNode }) {
  return (
    <section>
      <SectionTitle hint={hint}>{title}</SectionTitle>
      {children}
    </section>
  )
}

function ServerDetailBody({
  server: s,
  nodes,
  nodesReady,
  back,
}: {
  server: Server
  nodes: readonly NodeRow[]
  nodesReady: boolean
  back: { href: string; label: string }
}) {
  const [editing, setEditing] = useState(false)
  const [cutover, setCutover] = useState(false)
  const [rotating, setRotating] = useState(false)
  const [install, setInstall] = useState<InstallSecret | null>(null)
  const [confirm, setConfirm] = useState<'delete' | null>(null)
  const token = useIssueServerToken(setInstall)
  const status = useSetServerStatus()
  const remove = useDeleteServer(() => navigate('/servers'))
  const toggle = quickToggle(s.status)
  const live = serverBanner(s)
  // 这次进页后出过横幅：事情处理完换成一句「已处理」留在原处，下面的内容不往上跳（设计规范第 16 节）
  const [hadBanner, setHadBanner] = useState(false)
  if (live !== null && !hadBanner) setHadBanner(true)
  const banner = live ?? (hadBanner ? SETTLED_BANNER : null)
  // 节点、机器、网络各读各的接口：等齐了再一起画，先到的不会被顶走
  const ready = [nodesReady, settled(useServerInstances(s.id)), settled(useServerPeerLoss(s.id, s.enrolled)) || !s.enrolled].every(Boolean)
  // 与列表行菜单同一口径：草稿要先接入才能建节点
  const canCreateNode = s.status === 'ready' || (s.status === 'draft' && s.enrolled)
  const actionBusy = (token.isPending && token.variables?.id === s.id) || (status.isPending && status.variables?.server.id === s.id)

  const meters = serverMeters(s)
  const allMetersNull = meters.every((m) => m.percent === null)
  const lines = serverNodeLines(nodes, s.id)
  const now = useNow().getTime()
  const offer = upgradeOffer(s)
  const blockNote = upgradeBlockNote(s)
  const lastUp = lastUpgradeDetail(s)
  // 列表行只挂短标签（12-06），通道覆盖的原句在这里
  const coverage = serverTransportCoverage(s)
  const ip = serverPublicIp(s)
  const system = [s.os_name, s.architecture].filter(Boolean).join(' · ')

  return (
    <>
      <DetailPage
        back={back}
        title={<span className={css.mono}>{s.name}</span>}
        meta={
          <>
            <Status tone={serverStatusTone(s)} className={x.headState}>{serverStateView(s).label}</Status>
            <Region code={s.region_code} city={s.city} />
            {ip ? (
              <span className={x.ip}>
                <span className={css.mono}>{ip}</span>
                <CopyButton value={ip} label="复制公网 IP" />
              </span>
            ) : null}
          </>
        }
        actions={
          s.status !== 'retired' ? (
            <>
              <Button size="sm" icon={PencilEdit01Icon} onClick={() => setEditing(true)}>
                编辑
              </Button>
              <Menu
                label={`${s.name} 的更多操作`}
                triggerLabel="更多操作"
                className={x.headMenu}
                triggerClassName={x.menuBtn}
                trigger={<span aria-hidden="true">⋯</span>}
                align="end"
                entries={[
                  // 横幅上已经给了的动作不再列一遍
                  ...(banner?.action?.kind === 'token' ? [] : [{ key: 'token', label: '安装令牌', disabled: actionBusy, onSelect: () => token.mutate(s) }]),
                  ...(canCreateNode && banner?.action?.kind !== 'new-node'
                    ? [{ key: 'node', label: '新建节点', onSelect: () => navigate('/nodes/nodes', { query: { new: s.id } }) }]
                    : []),
                  ...(s.node_count > 0 ? [{ key: 'cutover', label: '更换机器', onSelect: () => setCutover(true) }] : []),
                  { key: 'rotate', label: '换代理身份', onSelect: () => setRotating(true) },
                ]}
              />
            </>
          ) : undefined
        }
        side={
          <SideFacts label="服务器信息">
            {/* 状态、地区、IP 在页头，维护原因在横幅，在役数在「节点」标题旁：这里只放别处没有的 */}
            <SideFact label="最近心跳">{s.last_heartbeat_at ? <Time at={s.last_heartbeat_at} now={new Date(now)} /> : '从未'}</SideFact>
            {s.agent_version ? (
              <SideFact label="节点端版本">
                <div>{s.agent_version}</div>
                {offer ? <div className={css.faint}>{offer}</div> : null}
                {blockNote ? <div className={css.faint}>{blockNote}</div> : null}
              </SideFact>
            ) : null}
            {lastUp ? (
              <SideFact label="最近一次升级">
                <div>
                  <Tag tone={lastUp.tone}>{lastUp.label}</Tag>
                </div>
                <div className={css.faint}>{lastUp.text}</div>
                <div className={css.faint}><Time at={s.last_upgrade!.updated_at} variant="absolute" /></div>
              </SideFact>
            ) : null}
            {coverage ? (
              <SideFact label="控制通道">
                <div>{[transportLabel(s.transport), coverage.label === '仅 gRPC' ? '没有备用通道' : coverage.label].filter(Boolean).join(' · ')}</div>
                {coverage.label === '备用通道已配置' ? null : <div className={css.faint}>{coverage.hint}</div>}
              </SideFact>
            ) : null}
            {system ? <SideFact label="系统">{system}</SideFact> : null}
            {s.ddns_host ? (
              <SideFact label="动态域名">
                <span className={css.mono}>{s.ddns_host}</span>
              </SideFact>
            ) : null}
            {s.public_ipv6 && s.public_ipv6 !== ip ? (
              <SideFact label="公网 IPv6">
                <span className={css.mono}>{s.public_ipv6}</span>
              </SideFact>
            ) : null}
            {s.notes ? <SideFact label="备注">{s.notes}</SideFact> : null}
            {/* 横幅收起后才出现，放最后，不把上面几项挤下去 */}
            {live === null && s.status_reason ? <SideFact label="状态说明">{s.status_reason}</SideFact> : null}
          </SideFacts>
        }
      >
        {banner ? (
          <HoldBanner settled={live === null}>
            <StatusBanner
              tone={banner.tone}
              title={banner.title}
              body={banner.body}
              action={
                banner.action?.kind === 'token'
                  ? { label: banner.action.label, onClick: () => token.mutate(s), disabled: actionBusy }
                  : banner.action?.kind === 'restore' && toggle
                    ? { label: banner.action.label, onClick: () => status.mutate({ server: s, to: toggle.to, done: toggle.done }), disabled: actionBusy }
                    : banner.action?.kind === 'new-node'
                      ? { label: banner.action.label, href: href('/nodes/nodes', { new: s.id }) }
                      : null
              }
            />
          </HoldBanner>
        ) : null}
        <div className={x.sections}>
          {allMetersNull && !s.enrolled ? null : (
            <Section title="占用">
              {allMetersNull ? <div className={css.faint}>{meterEmptyText(s)}</div> : <Meters meters={meters} stale={serverLink(s) === 'offline'} />}
            </Section>
          )}
          {!ready ? (
            <SkeletonView rows={4} />
          ) : (
          <>
          <Section title="节点" hint={`在役 ${s.serving_node_count} / 容量 ${s.capacity_nodes}`}>
            {lines.length === 0 ? (
              <div className={css.faint}>没有在役节点</div>
            ) : (
              <RowList label="这台服务器上的节点">
                {lines.map((n) => {
                  const run = runState(n)
                  const cert = certBadge(n.cert, now)
                  // 和节点列表同一句话：有问题写问题；列表里留空的已隐藏，这里没有开关，要写出来
                  const state = lineStatus(n, run, cert) ?? headStatus(n, run, cert)
                  const region = [formatRegion(n.region_code), n.city?.trim()].filter(Boolean).join(' · ')
                  return (
                    <Row
                      key={n.id}
                      lead={
                        regionLead(n.name) === 'flag' ? (
                          <span title={region} role="img" aria-label={region}>
                            <Flag code={n.region_code} />
                          </span>
                        ) : undefined
                      }
                      title={n.name}
                      meta={`${protocolLabel(n.node_type)} · ${addressLabel(n)}`}
                      value={<Status tone={STATUS_TONE[state.tone]}>{state.text}</Status>}
                      onClick={() => navigate(`/nodes/nodes/${n.id}`)}
                    />
                  )
                })}
              </RowList>
            )}
          </Section>
          <ServerInstances server={s} />
          {s.enrolled ? <ServerPeerLoss serverId={s.id} /> : null}
          <DangerRow
            title="删除服务器"
            description={deleteServerNotice(s)}
            actionLabel="删除"
            busy={remove.isPending}
            onAction={() => setConfirm('delete')}
          />
          </>
          )}
        </div>
      </DetailPage>

      {cutover ? <ServerCutoverModal server={s} nodes={nodes} onClose={() => setCutover(false)} /> : null}
      {rotating ? <ServerProxyRotateModal servers={[s]} initial={s.id} onClose={() => setRotating(false)} /> : null}

      <Modal open={editing} onClose={() => setEditing(false)} size="md" title={`编辑服务器 · ${s.name}`}>
        <ServerDetailEdit server={s} onCancel={() => setEditing(false)} onSaved={() => setEditing(false)} />
      </Modal>

      {install ? <InstallModal secret={install} onClose={() => setInstall(null)} /> : null}

      <ConfirmModal
        open={confirm === 'delete'}
        title={`删除服务器「${s.name}」？`}
        body={deleteServerNotice(s)}
        confirmLabel="删除服务器"
        tone="danger"
        onConfirm={() => {
          setConfirm(null)
          remove.mutate(s)
        }}
        onCancel={() => setConfirm(null)}
      />
    </>
  )
}
