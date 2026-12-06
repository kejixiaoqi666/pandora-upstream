import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { filenameFromDisposition, saveFile } from '../../../core/download'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Select, useToast } from '../../../ui'
import { useInvalidateGuard } from '../guard/queries'
import { EXPIRY_OPTIONS, SCOPE_LABEL } from '../guard/logic'
import { addRulesResponse, RULE_SCOPES, type RuleAction, type RuleScope } from '../guard/schemas'
import { addPreset, presetNameProblem, presetSummary, removePreset, savePresets, useAccessPresets } from './access-presets'
import { accessExportQuery, type AccessFilter } from './logic'
import { useFailure, useIntentKey } from './queries'
import css from './security.module.css'

// 访问日志的三件工具（2026-11-10 第 3 批，对照订阅网关）：按当前筛选导出 CSV、常用筛选存成预设、
// 勾选几行后把这些 IP 一次加进拦截或放行名单。

/** 按当前筛选导出 CSV（后端最多 5000 行，每次写一条审计） */
export function AccessExportButton({ filter }: { filter: AccessFilter }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [busy, setBusy] = useState(false)
  const run = async () => {
    setBusy(true)
    try {
      const res = await api.requestRaw('v1/access-log/export', { query: accessExportQuery(filter) })
      saveFile(await res.blob(), filenameFromDisposition(res.headers.get('Content-Disposition'), 'access-log.csv'))
      toast('访问日志已导出（按当前筛选，最多 5000 条）')
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }
  return (
    <Button size="sm" variant="secondary" busy={busy} onClick={() => void run()} title="按当前分段与筛选导出 CSV，最多 5000 条；导出会记进审计">
      导出
    </Button>
  )
}

/** 预设条：已存的预设一键套用，「存为预设」把当前筛选存下，「管理」里删除 */
export function AccessPresetBar({ filter, onApply }: { filter: AccessFilter; onApply: (f: AccessFilter) => void }) {
  const presets = useAccessPresets()
  const [dialog, setDialog] = useState<'save' | 'manage' | null>(null)
  return (
    <div className={css.presetBar}>
      <span className={css.faint}>常用筛选</span>
      {presets.length === 0 && <span className={css.faint}>还没有，设好筛选后点「存为预设」</span>}
      {presets.map((p) => (
        <button key={p.name} type="button" className={css.presetChip} title={presetSummary(p.filter)} onClick={() => onApply(p.filter)}>
          {p.name}
        </button>
      ))}
      <span className={css.spacer} />
      <button type="button" className={css.inlineClear} onClick={() => setDialog('save')}>
        存为预设
      </button>
      {presets.length > 0 && (
        <button type="button" className={css.inlineClear} onClick={() => setDialog('manage')}>
          管理
        </button>
      )}
      {dialog === 'save' && <SavePresetDialog filter={filter} onClose={() => setDialog(null)} />}
      {dialog === 'manage' && <ManagePresetsDialog onClose={() => setDialog(null)} />}
    </div>
  )
}

function SavePresetDialog({ filter, onClose }: { filter: AccessFilter; onClose: () => void }) {
  const presets = useAccessPresets()
  const toast = useToast()
  const [name, setName] = useState('')
  const [error, setError] = useState<string | undefined>()
  const submit = () => {
    const problem = presetNameProblem(name)
    setError(problem ?? undefined)
    if (problem) return
    savePresets(addPreset(presets, name, filter))
    toast(`已存为「${name.trim()}」`)
    onClose()
  }
  const replacing = presets.some((p) => p.name === name.trim())
  return (
    <Modal
      open
      onClose={onClose}
      size="sm"
      title="存为常用筛选"
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" onClick={submit}>
            {replacing ? '覆盖' : '保存'}
          </Button>
        </>
      }
    >
      <p className={css.faint}>当前筛选：{presetSummary(filter)}</p>
      <Input
        label="名字"
        value={name}
        maxLength={20}
        onChange={(e) => setName(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') submit()
        }}
        error={error}
        hint={replacing ? '同名的预设会被覆盖' : '只存在这台浏览器里，最多 10 个'}
      />
    </Modal>
  )
}

function ManagePresetsDialog({ onClose }: { onClose: () => void }) {
  const presets = useAccessPresets()
  return (
    <Modal
      open
      onClose={onClose}
      size="sm"
      title="管理常用筛选"
      actions={
        <Button size="dialog" onClick={onClose}>
          完成
        </Button>
      }
    >
      {presets.length === 0 ? (
        <p className={css.faint}>已经没有预设了。</p>
      ) : (
        <ul className={css.presetList}>
          {presets.map((p) => (
            <li key={p.name}>
              <span className={css.strong}>{p.name}</span>
              <span className={css.faint}>{presetSummary(p.filter)}</span>
              <span className={css.spacer} />
              <button type="button" className={css.inlineClear} onClick={() => savePresets(removePreset(presets, p.name))}>
                删除
              </button>
            </li>
          ))}
        </ul>
      )}
    </Modal>
  )
}

const SCOPE_OPTIONS = RULE_SCOPES.map((v) => ({ value: v, label: SCOPE_LABEL[v] }))

/** 把勾选的来源 IP 一次加进名单（走防御名单的 POST v1/guard/rules，网段与自锁的校验在后端） */
export function AddIpsDialog({ ips, action, onClose, onDone }: { ips: string[]; action: RuleAction; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [scope, setScope] = useState<RuleScope>('all')
  const [expires, setExpires] = useState(action === 'deny' ? '1440' : '0')
  const [note, setNote] = useState('从访问日志加入')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const word = action === 'deny' ? '拦截' : '放行'
  const add = useMutation({
    mutationFn: () => {
      const body = { kind: 'ip', action, scope, values: ips, note: note.trim(), reason: reason.trim(), expires_minutes: Number(expires) }
      return api.post('v1/guard/rules', addRulesResponse, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: (r) => {
      intent.reset()
      toast(`已加入${word}名单 ${r.added} 个${r.existing > 0 ? `，${r.existing} 个本来就在` : ''}`)
      void invalidate('rules')
      onDone()
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })
  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!add.isPending}
      size="md"
      title={`把 ${ips.length} 个 IP 加入${word}名单`}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={add.isPending}>
            取消
          </Button>
          <Button size="dialog" variant={action === 'deny' ? 'danger' : 'primary'} busy={add.isPending} onClick={() => add.mutate()}>
            加入{word}名单
          </Button>
        </>
      }
    >
      <p className={css.ipPreview}>{ips.join('、')}</p>
      {errors.values && <p className={css.fieldError}>{errors.values}</p>}
      <div className={css.formRow}>
        <Select label="范围" options={SCOPE_OPTIONS} value={scope} onChange={(e) => setScope(e.target.value as RuleScope)} />
        <Select label="有效期" options={EXPIRY_OPTIONS} value={expires} onChange={(e) => setExpires(e.target.value)} error={errors.expires_minutes} />
      </div>
      <Input label="备注（选填）" value={note} onChange={(e) => setNote(e.target.value)} error={errors.note} />
      <Input label="修改原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} error={errors.reason} />
    </Modal>
  )
}
