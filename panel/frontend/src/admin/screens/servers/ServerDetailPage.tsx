import { PencilEdit01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatDateTime } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, Input, Modal, QueryView, Region, Tag, TextArea, useToast } from '../../../ui'
import {
  Callout,
  DangerRow,
  DetailPage,
  Row,
  RowList,
  SectionTitle,
  SideFact,
  SideFacts,
  StatusDot,
  type StatusTone,
  StatusBanner,
} from '../../kit'
import {
  meterEmptyText,
  quickToggle,
  serverStateView,
  deleteServerNotice,
  serverMeters,
  serverNodeLines,
  serverSubtitle,
  serverTransportCoverage,
  type Meter,
} from './logic'
import { capacityMinimum, patchServerBody, serverFormFrom, validateServerForm, type ServerForm } from './server-form'
import { lastUpgradeDetail, upgradeBlockNote, upgradeOffer } from './upgrade'
import x from '../nodes/infra.module.css'
import { InstallModal } from './InstallModal'
import { serverBanner } from './server-banner'
import { ServerCutoverModal } from './ServerCutoverModal'
import { ServerProxyRotateModal } from './ServerProxyRotateModal'
import { ServerInstances } from './ServerInstances'
import { ServerPeerLoss } from './ServerPeerLoss'
import { addressLabel, heartbeatLabel, nodeState, protocolLabel, type Tone } from '../nodes/logic'
import css from '../nodes/nodes.module.css'
import { useFailure, useInvalidateNodes, useNodes, useServers } from '../nodes/queries'
import { serverSchema, type Server } from './schemas'
import type { NodeRow } from '../nodes/schemas'
import { useDeleteServer, useIssueServerToken, useSetServerStatus, type InstallSecret } from './server-actions'

// ---------------------------------------------------------------------------
// 占用条：CPU、内存、磁盘（样稿 .meters / .meter 三行）
// ---------------------------------------------------------------------------
/** compact：服务器列表用，三项横排、每项「标签 百分比」下面一条细条，整格两行高 */
export function Meters({ meters, compact = false }: { meters: readonly Meter[]; compact?: boolean }) {
  return (
    <div className={compact ? x.metersCompact : x.meters}>
      {meters.map((m) => (
        <div key={m.label} className={compact ? x.meterCompact : x.meter}>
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
              className={`${x.meterFill} ${m.level === 'normal' ? '' : x[`meter_${m.level}`]}`}
              style={{ width: `${m.percent ?? 0}%` }}
            />
          </span>
          <span>{m.percent === null ? '—' : `${m.percent}%`}</span>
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
  capacity: { label: '容量（最多几个节点）', err: 'capacity_nodes', mono: true, hint: '这台机器最多放几个节点；草稿、在役、停用的节点都占容量' },
  notes: { label: '备注', err: 'notes', hint: '最多 2000 个字符' },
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
            rows={3}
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

/** 状态点色：在线绿、离线红、未接入与已退役灰（serverStateView） */
export function serverStatusTone(s: Server): StatusTone {
  const tone = serverStateView(s).tone
  if (tone === 'ok') return 'ok'
  if (tone === 'danger') return 'bad'
  return 'off'
}

function nodeStatusTone(tone: Tone): StatusTone {
  if (tone === 'ok') return 'ok'
  if (tone === 'danger') return 'bad'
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

  return <ServerDetailBody server={server} nodes={nodes.data?.nodes ?? []} back={back} />
}

function ServerDetailBody({
  server: s,
  nodes,
  back,
}: {
  server: Server
  nodes: readonly NodeRow[]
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
  const banner = serverBanner(s)
  const actionBusy = (token.isPending && token.variables?.id === s.id) || (status.isPending && status.variables?.server.id === s.id)

  const meters = serverMeters(s)
  const allMetersNull = meters.every((m) => m.percent === null)
  const lines = serverNodeLines(nodes, s.id)
  const offer = upgradeOffer(s)
  const blockNote = upgradeBlockNote(s)
  const lastUp = lastUpgradeDetail(s)
  // 列表行只挂短标签（12-06），通道覆盖的原句在这里
  const coverage = serverTransportCoverage(s)

  return (
    <>
      <DetailPage
        back={back}
        title={<span className={css.mono}>{s.name}</span>}
        meta={
          <>
            <StatusDot tone={serverStatusTone(s)}>{serverStateView(s).label}</StatusDot>
            <Region code={s.region_code} city={s.city} />
            <span>{serverSubtitle(s)}</span>
          </>
        }
        actions={
          s.status !== 'retired' ? (
            <>
              {toggle ? (
                <Button size="sm" variant="secondary" disabled={actionBusy} onClick={() => status.mutate({ server: s, to: toggle.to, done: toggle.done })}>
                  {toggle.label}
                </Button>
              ) : null}
              <Button
                size="sm"
                variant={s.status === 'draft' && !s.enrolled ? 'primary' : 'secondary'}
                disabled={actionBusy}
                onClick={() => token.mutate(s)}
              >
                安装令牌
              </Button>
              {s.status === 'draft' && s.enrolled ? (
                <Button size="sm" variant="secondary" onClick={() => navigate('/nodes/nodes', { query: { new: s.id } })}>
                  新建节点
                </Button>
              ) : null}
              {s.node_count > 0 ? (
                <Button size="sm" variant="secondary" onClick={() => setCutover(true)}>
                  更换机器
                </Button>
              ) : null}
              <Button size="sm" variant="secondary" onClick={() => setRotating(true)}>
                换代理身份
              </Button>
              <Button size="sm" icon={PencilEdit01Icon} onClick={() => setEditing(true)}>
                编辑
              </Button>
            </>
          ) : undefined
        }
        side={
          <SideFacts label="服务器信息">
            <SideFact label="状态">
              <div>{serverStateView(s).label}</div>
              {s.status_reason ? <div className={css.faint}>原因：{s.status_reason}</div> : null}
            </SideFact>
            <SideFact label="地区">
              <Region code={s.region_code} city={s.city} />
            </SideFact>
            <SideFact label="公网 IPv4">
              <span className={css.mono}>{s.public_ipv4 || '—'}</span>
            </SideFact>
            {s.ddns_host ? (
              <SideFact label="动态域名">
                <span className={css.mono}>{s.ddns_host}</span>
              </SideFact>
            ) : null}
            {s.public_ipv6 ? (
              <SideFact label="公网 IPv6">
                <span className={css.mono}>{s.public_ipv6}</span>
              </SideFact>
            ) : null}
            <SideFact label="Agent">
              <div>{s.agent_version ?? '未连接'}</div>
              {offer ? <div className={css.faint}>{offer}</div> : null}
              {blockNote ? <div className={css.faint}>{blockNote}</div> : null}
            </SideFact>
            {coverage ? (
              <SideFact label="控制通道">
                <div>{coverage.label}</div>
                <div className={css.faint}>{coverage.hint}</div>
              </SideFact>
            ) : null}
            <SideFact label="最近一次升级">
              {lastUp === null ? (
                '还没有在线升级过'
              ) : (
                <>
                  <div>
                    <Tag tone={lastUp.tone}>{lastUp.label}</Tag>
                  </div>
                  <div className={css.faint}>{lastUp.text}</div>
                  <div className={css.faint}>{formatDateTime(s.last_upgrade!.updated_at)}</div>
                </>
              )}
            </SideFact>
            <SideFact label="最近心跳">{heartbeatLabel(s.last_heartbeat_at)}</SideFact>
            {s.os_name ? <SideFact label="系统">{s.os_name}</SideFact> : null}
            {s.architecture ? <SideFact label="架构">{s.architecture}</SideFact> : null}
            <SideFact label="在役 / 容量">
              <span className={x.snodeCount}>{`${s.serving_node_count} / ${s.capacity_nodes}`}</span>
            </SideFact>
            <SideFact label="备注">{s.notes || '—'}</SideFact>
          </SideFacts>
        }
      >
        <StatusBanner
          tone={banner.tone}
          title={banner.title}
          body={banner.body}
          action={
            banner.action?.kind === 'token'
              ? { label: banner.action.label, onClick: () => token.mutate(s), disabled: actionBusy }
              : banner.action?.kind === 'new-node'
                ? { label: banner.action.label, href: href('/nodes/nodes', { new: s.id }) }
                : null
          }
        />
        <div className={css.stack}>
          <SectionTitle>占用</SectionTitle>
          {allMetersNull ? <Callout>{meterEmptyText(s)}</Callout> : <Meters meters={meters} />}
          <SectionTitle hint={`在役 ${s.serving_node_count} / 容量 ${s.capacity_nodes}`}>节点</SectionTitle>
          {lines.length === 0 ? (
            <div className={css.faint}>没有在役节点</div>
          ) : (
            <RowList label="这台服务器上的节点">
              {lines.map((n) => {
                const state = nodeState(n)
                return (
                  <Row
                    key={n.id}
                    lead={<span className={x.cc}>{n.country_code ?? '—'}</span>}
                    title={n.name}
                    meta={`${protocolLabel(n.node_type)} · ${addressLabel(n)}`}
                    value={<StatusDot tone={nodeStatusTone(state.tone)}>{state.label}</StatusDot>}
                    onClick={() => navigate(`/nodes/nodes/${n.id}`)}
                  />
                )
              })}
            </RowList>
          )}
          <ServerInstances server={s} />
          <ServerPeerLoss serverId={s.id} />
          <DangerRow
            title="删除服务器"
            description={deleteServerNotice(s)}
            actionLabel="删除"
            busy={remove.isPending}
            onAction={() => setConfirm('delete')}
          />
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
