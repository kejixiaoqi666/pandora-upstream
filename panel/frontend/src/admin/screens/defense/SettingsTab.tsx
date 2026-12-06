import { useState, type FormEvent } from 'react'
import { useApi } from '../../../shell/runtime'
import { noContent } from '../../../core/api'
import { Button, Card, ConfirmModal, HoldButton, Input, Modal, QueryView, Segmented, Select, Tag, useToast } from '../../../ui'
import { Callout, SaveBar } from '../../kit'
import { buildGroupBody, buildGroupDelete, buildSettingsBody, changeLines, effectiveLine, effectiveMode, formOf, groupSummary, LEVELS, MODE_LABEL, MODE_OPTIONS, NOTE_MAX, presetOf, PRESETS, sameForm, weakens, type LevelDef, type PresetKey, type SettingsForm } from './logic'
import { useDefenseGroups, useDefenseSettings, useFailure, useIntentKey, useInvalidateDefense } from './queries'
import { groupSchema, settingsResponse, type DefenseGroup, type DefenseMode, type DefenseSettings } from './schemas'
import { formatDateTime } from '../../../core/format'
import { usePools } from '../nodes/queries'
import type { Pool } from '../nodes/schemas'
import css from './defense.module.css'

export function SettingsTab() {
  const settings = useDefenseSettings()
  return (
    <QueryView query={settings} rows={5} isEmpty={() => false} empty={null}>
      {(s) => <SettingsEditor key={s.revision} saved={s} />}
    </QueryView>
  )
}

function SettingsEditor({ saved }: { saved: DefenseSettings }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const base = formOf(saved)
  const [form, setForm] = useState<SettingsForm>(base)
  const [note, setNote] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [confirming, setConfirming] = useState(false)
  const dirty = !sameForm(form, base)
  const set = <K extends keyof SettingsForm>(key: K, value: DefenseMode) => setForm((f) => ({ ...f, [key]: value }))
  const preset = presetOf(form)
  // 当前不是任何预设时默认把分级开关展开，免得“自定义”的内容藏起来
  const [advancedOpen, setAdvancedOpen] = useState(presetOf(base) === null)
  const presetOptions: { value: PresetKey | 'custom'; label: string }[] = PRESETS.map((p) => ({ value: p.key, label: p.label }))
  if (preset === null) presetOptions.push({ value: 'custom', label: '自定义' })
  const pickPreset = (key: PresetKey | 'custom') => {
    const p = PRESETS.find((x) => x.key === key)
    if (p) setForm(p.form)
  }

  const submit = async () => {
    const built = buildSettingsBody(form, note)
    if (!built.ok) {
      setErrors(built.errors)
      setConfirming(false)
      return
    }
    try {
      await api.put('v1/node-defense/settings', settingsResponse, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('防御开关已保存，在线节点会很快应用')
      setConfirming(false)
    } catch (e) {
      setConfirming(false)
      fail(e, { fields: setErrors, intent })
    } finally {
      void invalidate()
    }
  }

  const lines = changeLines(base, form)
  const weaker = weakens(base, form)

  return (
    <div className={css.stack}>
      <Callout>
        开关由面板保存并下发给在线节点；节点本地 defense.json 里把总开关设为「关闭」时永远优先，面板无法覆盖。多个面板共用一个节点时，节点取各面板中最保守的那一档。
      </Callout>

      <Card title="防御档位" subtitle={`第 ${saved.revision} 版 · 更新于 ${formatDateTime(saved.updated_at)}`} extra={<Tag tone={form.mode === 'enforce' ? 'ok' : form.mode === 'monitor' ? 'info' : 'neutral'}>{MODE_LABEL[form.mode]}</Tag>}>
        <div className={css.presetBox}>
          <Segmented label="防御档位" options={presetOptions} value={preset?.key ?? 'custom'} onChange={pickPreset} />
          <div className={css.rowDesc}>{preset ? preset.summary : `自定义：${effectiveLine(form)}。`}</div>
          {saved.note !== '' && <div className={css.noteQuiet}>上次修改原因：{saved.note}</div>}
        </div>
      </Card>

      <details className={css.advanced} open={advancedOpen} onToggle={(e) => setAdvancedOpen(e.currentTarget.open)}>
        <summary className={css.advancedHead}>高级：总开关与分级开关</summary>
        <div className={css.stack}>
      <Card
        flush
        title="总开关"
        subtitle={`第 ${saved.revision} 版 · 更新于 ${formatDateTime(saved.updated_at)}`}
        extra={<Tag tone={form.mode === 'enforce' ? 'ok' : form.mode === 'monitor' ? 'info' : 'neutral'}>{MODE_LABEL[form.mode]}</Tag>}
      >
        <div className={css.row}>
          <div className={css.rowMain}>
            <div className={css.rowTitle}>节点防御引擎</div>
            <div className={css.rowDesc}>各级的上限：关闭 = 节点只管收集，不做任何处置；仅观察 = 各级只记账（会写“如果执行会怎样”的计数），不动连接；强制执行 = 各级按自己的档位运行。</div>
          </div>
          <Segmented label="总开关" options={MODE_OPTIONS} value={form.mode} onChange={(v) => set('mode', v)} />
        </div>
      </Card>

      <Card title="分级处置" subtitle="实际生效取该级与总开关里较低的一档" flush>
        {LEVELS.map((l) => (
          <LevelRow key={l.key} level={l} value={form[l.key]} effective={effectiveMode(form, l.key)} onChange={(v) => set(l.key, v)} />
        ))}
      </Card>
        </div>
      </details>

      <Card title="修改原因" subtitle="改动会下发给全部节点；写了原因会进审计，也显示在本页">
        <Input
          label="原因"
          placeholder="例：压测前临时把 L3 降到仅观察，压完恢复"
          value={note}
          error={errors.note}
          hint={`选填，最多 ${NOTE_MAX} 字`}
          onChange={(e) => {
            setNote(e.target.value)
            setErrors((x) => ({ ...x, note: '' }))
          }}
        />
      </Card>

      <SaveBar
        dirty={dirty}
        onSave={() => {
          const built = buildSettingsBody(form, note)
          if (!built.ok) {
            setErrors(built.errors)
            return
          }
          setErrors({})
          setConfirming(true)
        }}
        onReset={() => {
          setForm(base)
          setNote('')
          setErrors({})
        }}
        saveLabel="保存并下发"
      />

      <ConfirmModal
        open={confirming}
        tone={weaker ? 'danger' : 'primary'}
        title={weaker ? '调低防御档位？' : '保存防御开关？'}
        body={
          <ul className={css.changes}>
            {lines.map((l) => (
              <li key={l}>{l}</li>
            ))}
            <li className={css.changesNote}>原因：{note.trim()}</li>
            <li className={css.changesNote}>{weaker ? '调低后，对应的处置会在节点上立即减弱。' : '在线节点会很快应用；离线节点上线后补发。'}保存会写入审计（含原因）。</li>
          </ul>
        }
        confirmLabel="保存并下发"
        onCancel={() => setConfirming(false)}
        onConfirm={submit}
      />

      <details className={css.advanced}>
        <summary className={css.advancedHead}>高级：按权限组覆盖</summary>
        <GroupOverrides saved={saved} />
      </details>
    </div>
  )
}

/** 权限组覆盖：一个池可以单独把某几级收紧或放宽；同一台服务器挂多个池时逐级取最保守的一档。 */
function GroupOverrides({ saved }: { saved: DefenseSettings }) {
  const groups = useDefenseGroups()
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const pools = usePools()
  const [editing, setEditing] = useState<DefenseGroup | 'new' | null>(null)
  const [removing, setRemoving] = useState<DefenseGroup | null>(null)

  const remove = async (g: DefenseGroup, note: string) => {
    const built = buildGroupDelete(note)
    if (!built.ok) return
    try {
      // 路由上是 Idempotency("node_defense_group_settings_delete")，不带键会被 400 拦下
      await api.delete(`v1/node-defense/groups/${g.pool_id}`, noContent, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast(`已撤掉「${g.pool_name}」的覆盖，池里的节点回到全局开关`)
      setRemoving(null)
    } catch (e) {
      setRemoving(null)
      fail(e, { intent })
    } finally {
      void invalidate('groups')
    }
  }

  return (
    <Card
      title="按权限组覆盖"
      subtitle="一个池可以单独设档；同一台服务器挂着多个池时，每一级取最保守的那一档。没写覆盖的池跟随上面的全局开关。池的设置不能比全局更严：全局是仅观察时，池里设成强制也不会生效。"
      extra={
        <Button size="sm" variant="secondary" onClick={() => setEditing('new')}>
          新增覆盖
        </Button>
      }
      flush
    >
      <QueryView query={groups} rows={2} isEmpty={(d) => d.length === 0} empty={<div className={css.noteQuiet}>还没有权限组覆盖：所有节点都按上面的全局开关运行。</div>}>
        {(list) => (
          <>
            {list.map((g) => (
              <div key={g.pool_id} className={css.row}>
                <div className={css.rowMain}>
                  <div className={css.rowHead}>
                    <span className={css.rowTitle}>{g.pool_name}</span>
                    <Tag tone={modeTone(g.mode)}>{MODE_LABEL[g.mode]}</Tag>
                    {g.disabled && <Tag tone="warn">池已停用</Tag>}
                    <span className={css.noteQuiet}>第 {g.revision} 版</span>
                  </div>
                  <div className={css.rowDesc}>{groupSummary(g, saved)}</div>
                  {g.note !== '' && <div className={css.noteQuiet}>原因：{g.note}</div>}
                </div>
                <div className={css.rowActions}>
                  <Button size="sm" variant="secondary" disabled={g.disabled} onClick={() => setEditing(g)}>
                    修改
                  </Button>
                  <Button size="sm" variant="secondary" onClick={() => setRemoving(g)}>
                    撤销
                  </Button>
                </div>
              </div>
            ))}
          </>
        )}
      </QueryView>

      {editing !== null && (
        <GroupDialog
          group={editing === 'new' ? undefined : editing}
          base={saved}
          pools={pools.data ?? []}
          taken={(groups.data ?? []).map((g) => g.pool_id)}
          onClose={() => setEditing(null)}
        />
      )}
      {removing !== null && <GroupRemoveDialog group={removing} onCancel={() => setRemoving(null)} onConfirm={(note) => void remove(removing, note)} />}
    </Card>
  )
}

const modeTone = (m: DefenseMode) => (m === 'enforce' ? 'ok' : m === 'monitor' ? 'info' : 'neutral')

interface GroupDialogProps {
  /** 缺省表示新建 */
  group?: DefenseGroup
  base: DefenseSettings
  pools: readonly Pool[]
  /** 已经有覆盖的池不再出现在下拉里 */
  taken: readonly string[]
  onClose: () => void
}

function GroupDialog({ group, base, pools, taken, onClose }: GroupDialogProps) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [poolID, setPoolID] = useState(group?.pool_id ?? '')
  const [form, setForm] = useState<SettingsForm>(() =>
    group ? { mode: group.mode, level2: group.level2, level3: group.level3, level4: group.level4, level5: group.level5 } : formOf(base),
  )
  const [note, setNote] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const options = pools.filter((p) => p.status !== 'disabled' && (p.id === poolID || !taken.includes(p.id))).map((p) => ({ value: p.id, label: `${p.name}（${p.nodes} 个节点）` }))

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    if (busy) return
    const built = buildGroupBody({ pool_id: poolID, form, note })
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.put('v1/node-defense/groups', groupSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast(group ? `已更新「${group.pool_name}」的覆盖` : '已新增权限组覆盖')
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate('groups')
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title={group ? `修改「${group.pool_name}」的覆盖` : '新增权限组覆盖'}
      subtitle="覆盖只作用于这个池里的节点；改动进审计，原因选填"
      size={560}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            保存
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        {group === undefined && (
          <Select
            label="权限组"
            options={options}
            value={poolID}
            placeholder="选一个权限组"
            error={errors.pool_id}
            onChange={(e) => {
              setPoolID(e.target.value)
              setErrors((x) => ({ ...x, pool_id: '' }))
            }}
          />
        )}
        <div className={css.noteQuiet}>不写覆盖的级别跟随全局；这里设的档位与全局取较低的一档生效。</div>
        <div className={css.field}>
          <span className={css.fieldLabel}>总开关</span>
          <Segmented label="总开关" options={MODE_OPTIONS} value={form.mode} onChange={(v) => setForm((f) => ({ ...f, mode: v }))} />
        </div>
        {LEVELS.map((l) => (
          <div key={l.key} className={css.field}>
            <span className={css.fieldLabel}>{l.name}</span>
            <Segmented label={l.name} options={MODE_OPTIONS} value={form[l.key]} onChange={(v) => setForm((f) => ({ ...f, [l.key]: v }))} />
          </div>
        ))}
        <Input
          label="原因"
          placeholder="为什么给这个池单独设档"
          value={note}
          error={errors.note}
          hint={`选填，最多 ${NOTE_MAX} 字`}
          onChange={(e) => {
            setNote(e.target.value)
            setErrors((x) => ({ ...x, note: '' }))
          }}
        />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

function GroupRemoveDialog({ group, onCancel, onConfirm }: { group: DefenseGroup; onCancel: () => void; onConfirm: (note: string) => void }) {
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  return (
    <Modal
      open
      onClose={onCancel}
      eyebrow="敏感操作"
      title={`撤掉「${group.pool_name}」的覆盖？`}
      subtitle="池里的节点立即回到全局开关"
      size={480}
      actions={
        <>
          <Button size="dialog" onClick={onCancel}>
            取消
          </Button>
          <HoldButton
            onConfirm={() => {
              const built = buildGroupDelete(note)
              if (!built.ok) {
                setError(built.errors.note ?? '')
                throw new Error(built.errors.note ?? 'invalid')
              }
              onConfirm(note)
            }}
          >
            按住撤掉覆盖
          </HoldButton>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="原因"
          placeholder="为什么撤掉"
          value={note}
          error={error}
          hint={`选填，最多 ${NOTE_MAX} 字`}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
      </div>
    </Modal>
  )
}

function LevelRow({ level, value, effective, onChange }: { level: LevelDef; value: DefenseMode; effective: DefenseMode; onChange: (v: DefenseMode) => void }) {
  const capped = effective !== value
  return (
    <div className={css.row}>
      <div className={css.rowMain}>
        <div className={css.rowHead}>
          <span className={css.rowTitle}>{level.name}</span>
          {capped && <Tag tone="warn">受总开关限制，实际{MODE_LABEL[effective]}</Tag>}
        </div>
        <div className={css.rowDesc}>{level.desc}</div>
        {level.note && <div className={css.rowNote}>{level.note}</div>}
      </div>
      <Segmented label={level.name} options={MODE_OPTIONS} value={value} onChange={onChange} />
    </div>
  )
}
