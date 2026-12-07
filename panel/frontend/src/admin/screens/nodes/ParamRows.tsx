// 节点表单的协议参数行：按后端协议定义出字段、按条件显示、高级参数折叠（从 NodeForm.tsx 拆出）

import type { ReactNode } from 'react'
import { Button, Input, Select, Switch, TextArea } from '../../../ui'
import { protocolLabel } from './logic'
import {
  REALITY_KEYS,
  clearableSecret,
  enumOptions,
  protocolNotices,
  visibleFields,
  type FormValues,
  type ProtocolField,
} from './protocol-form'
import css from './form.module.css'
import type { ProtocolSchema } from './schemas'

function fieldLabel(f: ProtocolField): ReactNode {
  return (
    <>
      <span>{f.label}</span>
      {f.required && <span className={css.required}>*</span>}
      {f.sensitive && <span className={css.sensitive}>敏感</span>}
    </>
  )
}

export function ParamRows({
  nodeType,
  schema,
  fields,
  values,
  errors,
  disabled,
  onChange,
  creating,
  keepSecrets = false,
  cleared = new Set<string>(),
  onToggleClear,
  onGenerateReality,
  realityPending,
  showAdvanced,
  onToggleAdvanced,
}: {
  nodeType: string
  schema: ProtocolSchema
  fields: readonly ProtocolField[]
  values: FormValues
  errors: Record<string, string>
  disabled: boolean
  onChange: (path: string, v: string) => void
  creating: boolean
  keepSecrets?: boolean
  cleared?: ReadonlySet<string>
  onToggleClear?: (path: string) => void
  onGenerateReality?: () => void
  realityPending?: boolean
  showAdvanced: boolean
  onToggleAdvanced: () => void
}) {
  const visible = visibleFields(fields, values)
  const advancedCount = visible.filter((f) => f.advanced).length
  const rows = visible.filter((f) => showAdvanced || !f.advanced)
  const notices = protocolNotices(nodeType, values)

  if (!fields.length) return <div className={css.faint}>这个协议没有可配置的参数。</div>

  return (
    <div className={css.paramBlock}>
      <div className={css.paramHead}>
        <h4 className={css.paramTitle}>{protocolLabel(nodeType)} 参数</h4>
        {schema.note && <p className={css.paramNote}>{schema.note}</p>}
        {notices.map((n) => (
          <div key={n} className={css.notice}>{n}</div>
        ))}
      </div>
      {rows.map((f) => {
        const value = values[f.path] ?? ''
        const clearing = f.sensitive && cleared.has(f.path) && !value
        const listPh = f.kind === 'list' ? '可填多个，逗号分隔' : undefined
        const sensitivePh = creating
          ? undefined
          : clearing
            ? '保存时清空'
            : keepSecrets
              ? '已保存 · 留空保留原值'
              : undefined

        if (f.kind === 'enum') {
          return (
            <div key={f.path} className={css.paramRow}>
              <div className={css.paramLabel}>{fieldLabel(f)}</div>
              <div className={css.paramControl}>
                <Select
                  aria-label={f.label}
                  placeholder={f.required ? '选择' : undefined}
                  value={value}
                  error={errors[f.path]}
                  hint={f.hint}
                  disabled={disabled}
                  onChange={(e) => onChange(f.path, e.target.value)}
                  options={enumOptions(f)}
                />
              </div>
            </div>
          )
        }
        if (f.kind === 'boolean') {
          const on = value === 'true'
          return (
            <div key={f.path} className={css.paramRow}>
              <div className={css.paramLabel}>{fieldLabel(f)}</div>
              <div className={css.paramControl}>
                <div className={css.boolRow}>
                  <Switch checked={on} disabled={disabled} aria-label={f.label} onChange={(e) => onChange(f.path, e.target.checked ? 'true' : 'false')} />
                  <span className={css.boolText}>{on ? '开' : '关'}</span>
                </div>
                {errors[f.path] && <span className={css.required}>{errors[f.path]}</span>}
                {f.hint && !errors[f.path] && <span className={css.faint}>{f.hint}</span>}
              </div>
            </div>
          )
        }
        if (f.kind === 'json') {
          return (
            <div key={f.path} className={css.paramRow}>
              <div className={css.paramLabel}>{fieldLabel(f)}</div>
              <div className={css.paramControl}>
                <TextArea
                  aria-label={f.label}
                  mono
                  rows={2}
                  value={value}
                  error={errors[f.path]}
                  hint={f.hint}
                  disabled={disabled}
                  placeholder={(f.sensitive ? sensitivePh : undefined) ?? f.placeholder ?? 'JSON'}
                  onChange={(e) => onChange(f.path, e.target.value)}
                />
              </div>
            </div>
          )
        }

        const isPrivateKey = f.path === REALITY_KEYS.private_key
        const input = (
          <Input
            aria-label={f.label}
            mono
            type={f.sensitive ? 'password' : 'text'}
            autoComplete={f.sensitive ? 'new-password' : 'off'}
            inputMode={f.kind === 'number' || schema.property_types?.[f.path] === 'number' ? 'decimal' : undefined}
            value={value}
            error={errors[f.path]}
            disabled={disabled}
            placeholder={sensitivePh ?? f.placeholder ?? listPh}
            hint={clearing ? '保存时会清空原值' : f.hint}
            onChange={(e) => onChange(f.path, e.target.value)}
          />
        )

        return (
          <div key={f.path} className={css.paramRow}>
            <div className={css.paramLabel}>{fieldLabel(f)}</div>
            <div className={css.paramControl}>
              <div className={css.paramInputRow}>
                {input}
                {isPrivateKey && onGenerateReality && (
                  <Button size="xs" busy={realityPending} disabled={disabled} onClick={onGenerateReality}>
                    生成密钥对
                  </Button>
                )}
                {!creating && keepSecrets && clearableSecret(f) && onToggleClear && (
                  <Button size="xs" variant="text" disabled={disabled || Boolean(value)} onClick={() => onToggleClear(f.path)}>
                    {clearing ? '撤回清空' : '清空'}
                  </Button>
                )}
              </div>
            </div>
          </div>
        )
      })}
      {advancedCount > 0 && (
        <button type="button" className={css.advToggle} onClick={onToggleAdvanced}>
          {showAdvanced ? '收起高级参数' : `显示高级参数（${advancedCount} 项）`}
        </button>
      )}
    </div>
  )
}
