import { useMutation } from '@tanstack/react-query'
import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Input, Select, useToast } from '../../../ui'
import { basicFromRow, clearedSecrets, patchBody, protocolChanged, validateBasic, type BasicForm } from './basic-form'
import { REGIONS, protocolLabel } from './logic'
import {
  editableProtocols,
  isSelectable,
  mapProtocolErrors,
  protocolDefaults,
  protocolFields,
  realityEnabled,
  realityKeypairToast,
  toFormValues,
  toProtocolConfig,
  withProtocolDefaults,
  withRealityKeypair,
  type FormValues,
} from './protocol-form'
import css from './form.module.css'
import { useFailure, useInvalidateNodes, useProtocolSchemas } from './queries'
import { adminNodeSchema, realityKeypairResponse, type AdminNode, type NodeDetail } from './schemas'
import { ParamRows } from './ParamRows'

export const REGION_CODES = new Set(REGIONS.map(([c]) => c))

export const REGION_OTHER = '__other'

function basicDirty(row: NodeDetail, b: BasicForm): boolean {
  const before = basicFromRow(row)
  return (
    b.name.trim() !== before.name ||
    b.nodeType !== before.nodeType ||
    b.host.trim() !== before.host ||
    b.port !== before.port ||
    Number(b.rate) !== row.traffic_rate ||
    b.country.trim().toUpperCase() !== before.country
  )
}

export function NodeForm({ node, onSaved, onDirtyChange }: { node: NodeDetail; onSaved: (saved: AdminNode) => void; onDirtyChange?: (dirty: boolean) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const schemas = useProtocolSchemas()

  const [basic, setBasic] = useState<BasicForm>(() => basicFromRow(node))
  const schema = schemas.data?.find((s) => s.node_type === basic.nodeType)
  const fields = useMemo(() => (schema ? protocolFields(schema) : []), [schema])
  const initial = useMemo(() => (schema && node.node_type === schema.node_type ? toFormValues(fields, node.protocol_config) : {}), [node, schema, fields])
  const [values, setValues] = useState<FormValues | null>(null)
  const current = values ?? initial
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [cleared, setCleared] = useState<ReadonlySet<string>>(new Set())
  const [confirmClear, setConfirmClear] = useState<string[] | null>(null)
  const [showAdvanced, setShowAdvanced] = useState(false)

  const keepSecrets = basic.nodeType === node.node_type
  const liveCleared = keepSecrets ? cleared : new Set<string>()

  // 这个节点现在用的实验协议留在下拉里（标「实验」），照常能改能存；别的实验协议不列
  const stable = editableProtocols(schemas.data ?? [], node.node_type ?? '')
  const legacy = node.node_type && !stable.some((s) => s.node_type === node.node_type)

  const dirty = basicDirty(node, basic) || protocolChanged(fields, initial, current, liveCleared, schema?.property_types)

  // 把「有未保存的修改」报给外层（详情弹窗用它决定关闭前要不要确认）
  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])

  const set = <K extends keyof BasicForm>(key: K, v: BasicForm[K]) => setBasic((b) => ({ ...b, [key]: v }))
  const setValue = (path: string, v: string) => {
    setValues(withProtocolDefaults(basic.nodeType, path, { ...current, [path]: v }))
    if (v && cleared.has(path)) setCleared(new Set([...cleared].filter((p) => p !== path)))
  }
  const toggleClear = (path: string) => setCleared(cleared.has(path) ? new Set([...cleared].filter((p) => p !== path)) : new Set([...cleared, path]))

  const resetForm = () => {
    setBasic(basicFromRow(node))
    setValues(null)
    setErrors({})
    setCleared(new Set())
    setShowAdvanced(false)
  }

  const save = useMutation({
    mutationFn: (body: Record<string, unknown>) => api.request(`v1/nodes/${node.id}`, adminNodeSchema, { method: 'PATCH', body }),
    onSuccess: (saved) => {
      setValues(null)
      setCleared(new Set())
      void invalidate()
      saved.warnings?.forEach((w) => toast(w, 'danger'))
      toast('已保存，约 30 秒内下发到节点')
      onSaved(saved)
    },
    onError: (error) => {
      if (isApiError(error) && error.status === 422 && Object.keys(error.fields).length) {
        const { byField, rest } = mapProtocolErrors(fields, error.fields)
        setErrors({ ...rest, ...byField })
        if (Object.keys(rest).length) toast(error.message, 'danger')
        return
      }
      if (isApiError(error, 'conflict') && error.fields.row_version) {
        toast('节点已被其他人修改，已刷新到最新；请确认后再保存', 'danger')
        void invalidate()
        return
      }
      if (isApiError(error, 'conflict') && error.fields.server_port) {
        setErrors({ server_port: error.fields.server_port })
        return
      }
      fail(error)
    },
  })

  const reality = useMutation({
    mutationFn: () => api.post('v1/nodes/reality-keypair', realityKeypairResponse),
    onSuccess: (k) => {
      const next = withRealityKeypair(current, k)
      setValues(next.values)
      toast(realityKeypairToast(next.keptShortId))
    },
    onError: (error) => fail(error),
  })

  const submit = (event?: FormEvent, confirmed = false) => {
    event?.preventDefault()
    const basicErrors = validateBasic(basic, false, node.serving_status === 'active')
    const { config, errors: protoErrors } = toProtocolConfig(fields, current, schema?.property_types, { keepSecrets, cleared: liveCleared })
    if (!schema && basic.nodeType) basicErrors.node_type = '这是旧协议，请重新选择协议'
    const all = { ...basicErrors, ...protoErrors }
    if (Object.keys(all).length) return setErrors(all)
    setErrors({})
    const changed = protocolChanged(fields, initial, current, liveCleared, schema?.property_types) || basic.nodeType !== node.node_type
    const clearing = clearedSecrets(fields, current, liveCleared)
    if (clearing.length && !confirmed) return setConfirmClear(clearing)
    const body = patchBody(node, basic, { changed, config })
    if (Object.keys(body).length === 1) return toast('没有改动')
    save.mutate(body)
  }

  const disabled = save.isPending

  return (
    <form className={css.editWrap} onSubmit={submit} noValidate>
      <section>
        <h4 className={css.editSectionTitle}>连接信息</h4>
        <div className={css.editGrid}>
          <Input label="名称" value={basic.name} onChange={(e) => set('name', e.target.value)} error={errors.name} disabled={disabled} maxLength={120} />
          <Input
            label="地区"
            mono
            maxLength={2}
            placeholder="如 HK"
            value={basic.country}
            error={errors.country_code}
            disabled={disabled}
            onChange={(e) => set('country', e.target.value.replace(/[^A-Za-z]/g, '').slice(0, 2).toUpperCase())}
          />
          <Input label="地址" mono value={basic.host} onChange={(e) => set('host', e.target.value)} error={errors.server_host} disabled={disabled} />
          <Input label="端口" mono inputMode="numeric" value={basic.port} onChange={(e) => set('port', e.target.value)} error={errors.server_port} disabled={disabled} />
          <Input label="流量倍率" mono inputMode="decimal" value={basic.rate} onChange={(e) => set('rate', e.target.value)} error={errors.traffic_rate} disabled={disabled} />
          <Input label="所在服务器" value={node.server_name ?? '未绑定'} hint="在「身份与操作」里绑定 / 改绑" disabled readOnly fieldClassName={css.span2} />
          <Select
            label="协议"
            placeholder="选择协议"
            value={basic.nodeType}
            onChange={(e) => {
              const next = stable.find((x) => x.node_type === e.target.value)
              set('nodeType', e.target.value)
              setValues(next ? protocolDefaults(protocolFields(next)) : {})
              setCleared(new Set())
            }}
            error={errors.node_type ?? (legacy ? '这是旧协议（只读兼容），保存前请重新选择协议' : undefined)}
            disabled={disabled}
            options={[
              ...(legacy && node.node_type ? [{ value: node.node_type, label: protocolLabel(node.node_type), disabled: true }] : []),
              ...stable.map((s) => ({ value: s.node_type, label: isSelectable(s) ? protocolLabel(s.node_type) : `${protocolLabel(s.node_type)}（实验）` })),
            ]}
          />
        </div>
      </section>

      <section>
        {!basic.nodeType ? (
          <div className={css.faint}>先选择协议。</div>
        ) : !schema ? (
          <div className={css.faint}>{schemas.isPending ? '正在读取协议定义…' : '没有这个协议的定义。'}</div>
        ) : (
          <>
            {fields.some((f) => f.sensitive) && (
              <div className={css.secretNote}>
                {keepSecrets
                  ? '敏感字段（标「敏感」）读接口不回显：留空保存会保留原值，要改就填新值；选填的敏感字段可以点「清空」删掉。'
                  : '换了协议，原来的敏感字段不会带过来：必填的敏感字段要重新填写。'}
              </div>
            )}
            <ParamRows
              nodeType={basic.nodeType}
              schema={schema}
              fields={fields}
              values={current}
              errors={errors}
              disabled={disabled}
              creating={false}
              keepSecrets={keepSecrets}
              cleared={liveCleared}
              onToggleClear={toggleClear}
              showAdvanced={showAdvanced}
              onToggleAdvanced={() => setShowAdvanced((v) => !v)}
              onChange={setValue}
              onGenerateReality={realityEnabled(basic.nodeType, current) ? () => reality.mutate() : undefined}
              realityPending={reality.isPending}
            />
          </>
        )}
      </section>

      <div className={css.stickyFoot}>
        <span className={css.footHint}>{dirty ? '有未保存的修改' : '保存后约 30 秒内下发到节点'}</span>
        <div className={css.footActions}>
          <Button type="button" onClick={resetForm} disabled={!dirty || disabled}>还原</Button>
          <Button type="submit" variant="primary" busy={save.isPending} disabled={!dirty || disabled}>保存</Button>
        </div>
      </div>

      <ConfirmModal
        open={confirmClear !== null}
        title="清空这些敏感字段？"
        body={`保存后这些字段的原值会被删掉，节点下次拉配置时生效：${(confirmClear ?? []).map((p) => fields.find((f) => f.path === p)?.label ?? p).join('、')}。不想删就取消，再点一次「清空」撤回。`}
        confirmLabel="清空并保存"
        tone="danger"
        onConfirm={() => {
          setConfirmClear(null)
          submit(undefined, true)
        }}
        onCancel={() => setConfirmClear(null)}
      />
    </form>
  )
}
