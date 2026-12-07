// 新建节点向导（从 NodeForm.tsx 拆出）

import { useMutation } from '@tanstack/react-query'
import { useEffect, useMemo, useRef, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, focusFirstError, Input, Modal, Select, Switch, useToast } from '../../../ui'
import { BASIC_STEP_KEYS, createBody, emptyBasic, validateBasic, type BasicForm } from './basic-form'
import { PROTOCOL_ORDER, REGIONS, protocolKind, protocolLabel, UNBOUND_HINT } from './logic'
import {
  REALITY_KEYS,
  isSelectable,
  mapProtocolErrors,
  protocolDefaults,
  protocolFields,
  realityEnabled,
  realityKeypairToast,
  toProtocolConfig,
  withProtocolDefaults,
  withRealityKeypair,
  type FormValues,
} from './protocol-form'
import { freePort, serverPickOptions, portHint, usedPorts } from './bind'
import { serverPublicIp, wizardServerHint } from '../servers/logic'
import css from './form.module.css'
import { PoolPicker } from './PoolPicker'
import { endsIntent, useFailure, useIntentKey, useInvalidateNodes, useNodes, usePools, useProtocolSchemas, useServers } from './queries'
import { adminNodeSchema, realityKeypairResponse, type AdminNode } from './schemas'
import { REGION_CODES, REGION_OTHER } from './NodeForm'
import { ParamRows } from './ParamRows'

export function NodeCreateWizard({
  open,
  onClose,
  onCreated,
  initialServerId,
}: {
  open: boolean
  onClose: () => void
  onCreated: (saved: AdminNode) => void
  initialServerId?: string
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const intent = useIntentKey()
  const schemas = useProtocolSchemas()
  const servers = useServers()
  const pools = usePools()
  const nodes = useNodes()
  const allNodes = useMemo(() => nodes.data?.nodes ?? [], [nodes.data])

  const stable = useMemo(() => (schemas.data ?? []).filter(isSelectable), [schemas.data])
  const defaultType = useMemo(() => PROTOCOL_ORDER.find((t) => stable.some((s) => s.node_type === t)) ?? stable[0]?.node_type ?? '', [stable])

  // 保存后立即显示（上线）；默认开，服务器没接入等上线不了时后端存成隐藏并说明原因
  const [activate, setActivate] = useState(true)
  const [basic, setBasic] = useState<BasicForm>(() => ({ ...emptyBasic(), serverId: initialServerId ?? '' }))
  const [values, setValues] = useState<FormValues>({})
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [countryCustom, setCountryCustom] = useState(false)
  const [showAdvanced, setShowAdvanced] = useState(false)
  const [confirmClose, setConfirmClose] = useState(false)
  const userTouched = useRef(false)
  const formRef = useRef<HTMLDivElement>(null)
  const portManual = useRef(false)
  const realityAutoDone = useRef(false)

  const schema = stable.find((s) => s.node_type === basic.nodeType)
  const fields = useMemo(() => (schema ? protocolFields(schema) : []), [schema])
  const current = values

  // 每次打开由调用方换 key 重挂载，状态从头开始。协议定义到了、还没选协议时，
  // 在渲染期预选第一个并填上它的默认值（React 文档「根据前一次渲染调整状态」的写法，不在 effect 里 setState）
  if (open && !basic.nodeType && defaultType) {
    const sch = stable.find((s) => s.node_type === defaultType)
    setBasic({ ...basic, nodeType: defaultType })
    setValues(protocolDefaults(sch ? protocolFields(sch) : []))
  }

  const setBasicKey = <K extends keyof BasicForm>(key: K, v: BasicForm[K]) => {
    userTouched.current = true
    setBasic((b) => ({ ...b, [key]: v }))
  }
  const setValue = (path: string, v: string) => {
    userTouched.current = true
    setValues(withProtocolDefaults(basic.nodeType, path, { ...current, [path]: v }))
    setErrors((e) => {
      const next = { ...e }
      delete next[path]
      return next
    })
  }

  // 地址空着（或还是上次自动填的）时，选服务器顺手填它的公网 IP（IPv4 优先，没有用 IPv6）；用户改过就不动
  const hostAuto = useRef('')
  const withServerHost = (b: BasicForm, serverId: string): BasicForm => {
    const sv = (servers.data ?? []).find((x) => x.id === serverId)
    const ip = sv ? serverPublicIp(sv) : ''
    if (!ip || (b.host.trim() !== '' && b.host !== hostAuto.current)) return b
    hostAuto.current = ip
    return { ...b, host: ip }
  }

  const applyServerId = (serverId: string) => {
    userTouched.current = true
    setBasic((b) => {
      if (!serverId) return { ...b, serverId: '' }
      const next = withServerHost({ ...b, serverId }, serverId)
      if (portManual.current) return next
      return { ...next, port: String(freePort(serverId, allNodes)) }
    })
  }

  const reality = useMutation({
    mutationFn: () => api.post('v1/nodes/reality-keypair', realityKeypairResponse),
  })

  const generateReality = () => {
    userTouched.current = true
    reality.mutate(undefined, {
      onSuccess: (k) => {
        const next = withRealityKeypair(current, k)
        setValues(next.values)
        toast(realityKeypairToast(next.keptShortId))
      },
      onError: (error) => fail(error),
    })
  }

  // 从服务器卡片「新建节点」预选时，列表到了且用户没手改端口则填空闲端口
  useEffect(() => {
    if (!open || !basic.serverId || portManual.current) return
    const sid = basic.serverId
    const want = String(freePort(sid, allNodes))
    setBasic((b) => {
      if (b.serverId !== sid) return b
      const next = withServerHost(b, sid)
      return next.port !== want ? { ...next, port: want } : next
    })
    // withServerHost 只读 servers.data 与 ref，随 servers.data 重跑即可
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, basic.serverId, allNodes, servers.data])

  // REALITY 可见且无私钥时自动生成一次（失败静默）
  const mutateReality = reality.mutate
  useEffect(() => {
    if (!open || realityAutoDone.current) return
    if (!realityEnabled(basic.nodeType, values)) return
    if ((values[REALITY_KEYS.private_key] ?? '').trim()) return
    realityAutoDone.current = true
    mutateReality(undefined, {
      onSuccess: (k) => setValues((v) => withRealityKeypair(v, k).values),
      onError: () => {},
    })
  }, [open, basic.nodeType, values, mutateReality])

  const pickProto = (nodeType: string) => {
    userTouched.current = true
    const sch = stable.find((s) => s.node_type === nodeType)
    const flds = sch ? protocolFields(sch) : []
    setBasic((b) => ({ ...b, nodeType }))
    setValues(protocolDefaults(flds))
    setErrors({})
    setShowAdvanced(false)
  }

  const regionSelectValue = countryCustom || (basic.country && !REGION_CODES.has(basic.country)) ? REGION_OTHER : basic.country

  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) => api.post('v1/nodes', adminNodeSchema, { body, idempotencyKey: intent.keyFor(body) }),
    onSuccess: (saved) => {
      intent.reset()
      void invalidate()
      saved.warnings?.forEach((w) => toast(w, 'danger'))
      onCreated(saved)
    },
    onError: (error) => {
      if (endsIntent(error)) intent.reset()
      if (isApiError(error) && error.status === 422 && Object.keys(error.fields).length) {
        const { byField, rest } = mapProtocolErrors(fields, error.fields)
        const all = { ...rest, ...byField }
        setErrors(all)
        focusFirstError(formRef.current ?? undefined)
        if (Object.keys(rest).some((k) => !BASIC_STEP_KEYS.includes(k as (typeof BASIC_STEP_KEYS)[number]))) toast(error.message, 'danger')
        return
      }
      if (isApiError(error, 'conflict') && error.fields.server_port) {
        setErrors({ server_port: error.fields.server_port })
        return
      }
      if (isApiError(error, 'conflict') && /名称/.test(error.message)) {
        setErrors({ name: error.message })
        return
      }
      fail(error, { intent })
    },
  })

  const requestClose = () => {
    if (save.isPending) return
    if (userTouched.current) setConfirmClose(true)
    else onClose()
  }

  const submitCreate = () => {
    const basicErrors = validateBasic(basic, true)
    const { config, errors: protoErrors } = toProtocolConfig(fields, current, schema?.property_types)
    const all = { ...basicErrors, ...protoErrors }
    if (Object.keys(all).length) {
      setErrors(all)
      focusFirstError(formRef.current ?? undefined)
      return
    }
    // 没绑服务器的节点保存后一律是隐藏，开关也就不提供（对比实验 P6）
    save.mutate({ ...createBody(basic, config), activate: activate && !!basic.serverId })
  }

  const disabled = save.isPending

  const selectedServer = basic.serverId ? (servers.data ?? []).find((sv) => sv.id === basic.serverId) : undefined
  const serverHint = !basic.serverId ? UNBOUND_HINT : wizardServerHint(selectedServer)
  const selectedPools = (pools.data ?? []).filter((p) => basic.poolIds.includes(p.id))
  const poolHint =
    selectedPools.length > 0 && selectedPools.every((p) => p.plan_names.length === 0)
      ? '所选权限组都还没绑套餐：节点上线后暂不服务用户，到「套餐」详情的权限组里打开它'
      : '节点可同时属于多个权限组，只服务绑定了其中任一组的套餐'

  return (
    <Modal
      open={open}
      onClose={requestClose}
      size={760}
      divided
      dismissible={!save.isPending}
      className={css.wizardPanel}
      bodyClassName={css.wizardBody}
      title="新建节点"
      footerStart={
        basic.serverId ? (
          <Switch label="保存后立即显示" checked={activate} disabled={disabled} onChange={(e) => setActivate(e.target.checked)} />
        ) : (
          <span className={css.faint}>绑定服务器后才能显示</span>
        )
      }
      actions={
        <>
          <Button size="dialog" onClick={requestClose} disabled={disabled}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={save.isPending} onClick={submitCreate} disabled={disabled || !basic.nodeType}>
            保存
          </Button>
        </>
      }
    >
      <div className={css.stepContent} ref={formRef}>
        <div className={css.formSection}>
          <div className={css.stepHead}>
            <div className={css.stepTitle}>协议</div>
          </div>
          <div className={css.protoGrid}>
              {PROTOCOL_ORDER.filter((t) => stable.some((s) => s.node_type === t)).map((t) => {
                const sch = stable.find((s) => s.node_type === t)!
                const on = basic.nodeType === t
                return (
                  <button
                    key={t}
                    type="button"
                    className={`${css.protoCard} ${on ? css.protoCardOn : ''}`}
                    onClick={() => pickProto(t)}
                  >
                    <span>{protocolLabel(sch.node_type)}</span>
                    <span className={css.protoKind}>{protocolKind(sch)}</span>
                  </button>
                )
              })}
          </div>
        </div>
        <div className={css.formSection}>
            <div className={css.stepHead}>
              <div className={css.stepTitle}>连接信息</div>
              <div className={css.stepSub}>客户端看到的名称和连接地址。</div>
            </div>
            <div className={css.connectGrid}>
              <Input
                label="节点名称"
                hint="显示在客户端的节点列表里"
                placeholder="HK-HKG-03"
                value={basic.name}
                error={errors.name}
                disabled={disabled}
                onChange={(e) => setBasicKey('name', e.target.value)}
              />
              <div>
                <Select
                  label="地区"
                  placeholder="选择地区"
                  value={regionSelectValue}
                  error={errors.country_code}
                  disabled={disabled}
                  onChange={(e) => {
                    const v = e.target.value
                    userTouched.current = true
                    if (v === REGION_OTHER) {
                      setCountryCustom(true)
                      setBasicKey('country', '')
                    } else {
                      setCountryCustom(false)
                      setBasicKey('country', v)
                    }
                    setErrors((er) => {
                      const next = { ...er }
                      delete next.country_code
                      return next
                    })
                  }}
                  options={[
                    ...REGIONS.map(([code, label]) => ({ value: code, label })),
                    { value: REGION_OTHER, label: '其他地区（手动输入）' },
                  ]}
                />
                {countryCustom && (
                  <Input
                    label="地区代码"
                    mono
                    maxLength={2}
                    hint="填 ISO 两位字母代码，如 MY、BR"
                    placeholder="例如 MY"
                    value={basic.country}
                    error={errors.country_code}
                    disabled={disabled}
                    onChange={(e) => setBasicKey('country', e.target.value.replace(/[^A-Za-z]/g, '').slice(0, 2).toUpperCase())}
                  />
                )}
              </div>
              <Input
                label="地址"
                hint="用户 App 连的公网 IP 或域名"
                placeholder="hk3.example.com"
                mono
                value={basic.host}
                error={errors.server_host}
                disabled={disabled}
                onChange={(e) => setBasicKey('host', e.target.value)}
              />
              <Input
                label="端口"
                hint={basic.serverId ? portHint(usedPorts(basic.serverId, allNodes)) : '暂不绑定时可以先空着，绑定服务器时要填'}
                mono
                inputMode="numeric"
                value={basic.port}
                error={errors.server_port}
                disabled={disabled}
                onChange={(e) => {
                  portManual.current = true
                  setBasicKey('port', e.target.value)
                }}
              />
              <div className={css.span2}>
                <Select
                  label="所在服务器"
                  hint={serverHint}
                  emptyOption="暂不绑定"
                  value={basic.serverId}
                  error={errors.server_id ?? errors.capacity_nodes}
                  disabled={disabled}
                  onChange={(e) => applyServerId(e.target.value)}
                  options={serverPickOptions(servers.data ?? [])}
                />
              </div>
              <div className={css.span2}>
                <PoolPicker
                  hint={poolHint}
                  value={basic.poolIds}
                  error={errors.pool_ids}
                  disabled={disabled}
                  onChange={(ids) => setBasicKey('poolIds', ids)}
                  pools={(pools.data ?? []).map((p) => ({
                    id: p.id,
                    name: p.name,
                    status: p.status,
                    note: p.plan_names.length === 0 ? '没绑套餐，暂不服务用户' : undefined,
                  }))}
                />
              </div>
            </div>
        </div>
        {schema && (
          <div className={css.formSection}>
          <ParamRows
            nodeType={basic.nodeType}
            schema={schema}
            fields={fields}
            values={current}
            errors={errors}
            disabled={disabled}
            creating
            showAdvanced={showAdvanced}
            onToggleAdvanced={() => setShowAdvanced((v) => !v)}
            onChange={setValue}
            onGenerateReality={realityEnabled(basic.nodeType, current) ? generateReality : undefined}
            realityPending={reality.isPending}
          />
          </div>
        )}
      </div>
      <ConfirmModal
        open={confirmClose}
        title="放弃这个节点？"
        body="已填的内容不会保存。"
        confirmLabel="放弃"
        onConfirm={() => {
          setConfirmClose(false)
          onClose()
        }}
        onCancel={() => setConfirmClose(false)}
      />
    </Modal>
  )
}
