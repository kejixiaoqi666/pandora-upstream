import { useState, type FormEvent } from 'react'
import { SaveScopeProvider, useSaveSection } from '../../../components/ui/save-scope'
import type { SaveResult } from '../../../components/ui/save-scope-logic'
import { useSaveConfirm } from '../../../components/ui/use-save-confirm'
import { SettingLine, SettingLines } from '../../../components/ui/setting-line'
import { useApi } from '../../../shell/runtime'
import { noContent } from '../../../core/api'
import { Button, Card, ConfirmModal, HoldButton, Menu, Modal, QueryView, Segmented, Select, Tag, useToast } from '../../../ui'
import { Fold, RadioCards } from '../../kit'
import { buildGroupBody, buildSettingsBody, changeLines, effectiveLine, effectiveMode, formOf, groupSummary, LEVELS, MODE_LABEL, MODE_OPTIONS, presetOf, PRESETS, weakens, type PresetKey, type SettingsForm } from './logic'
import { useDefenseGroups, useDefenseSettings, useFailure, useIntentKey, useInvalidateDefense } from './queries'
import { groupSchema, settingsResponse, type DefenseGroup, type DefenseMode, type DefenseSettings } from './schemas'
import { formatDateTime } from '../../../core/format'
import { usePools } from '../nodes/queries'
import type { Pool } from '../nodes/schemas'
import css from './defense.module.css'

const WORDING = { verb: '保存', button: '保存并下发', done: '防御开关已保存，在线节点会很快应用' }

export function SettingsTab() {
  const settings = useDefenseSettings()
  const [groupsOpen, setGroupsOpen] = useState(false)
  return (
    <SaveScopeProvider wording={WORDING}>
      <div className={css.stack}>
        <QueryView query={settings} rows={5} isEmpty={() => false} empty={null}>
          {(s) => (
            <>
              <SettingsEditor key={s.revision} saved={s} />
              <Fold title="按权限组覆盖" hint="给某个权限组的节点单独设档" open={groupsOpen} onToggle={setGroupsOpen}>
                <GroupOverrides saved={s} />
              </Fold>
            </>
          )}
        </QueryView>
      </div>
    </SaveScopeProvider>
  )
}

const PRESET_CARDS = PRESETS.map((p) => ({ value: p.key, title: p.label, description: p.summary }))

function SettingsEditor({ saved }: { saved: DefenseSettings }) {
  const api = useApi()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const base = formOf(saved)
  const [form, setForm] = useState<SettingsForm>(base)
  // 每次保存都先列出改了什么
  const confirm = useSaveConfirm()
  const set = <K extends keyof SettingsForm>(key: K, value: DefenseMode) => setForm((f) => ({ ...f, [key]: value }))
  const preset = presetOf(form)
  // 当前不是任何预设时默认把分级开关展开，免得“自定义”的内容藏起来
  const [advancedOpen, setAdvancedOpen] = useState(presetOf(base) === null)
  const pickPreset = (key: PresetKey | 'custom') => {
    const p = PRESETS.find((x) => x.key === key)
    if (p) setForm(p.form)
  }
  const lines = changeLines(base, form)
  const weaker = weakens(base, form)

  const save = async (): Promise<SaveResult> => {
    if (!(await confirm.ask())) return false
    const body = buildSettingsBody(form)
    try {
      await api.put('v1/node-defense/settings', settingsResponse, { body, idempotencyKey: intent.keyFor(body) })
      intent.reset()
      return true
    } catch (e) {
      fail(e, { intent })
      return false
    } finally {
      await invalidate()
    }
  }
  useSaveSection({
    count: lines.length,
    save,
    reset: () => setForm(base),
  })

  return (
    <>
      {/* 自定义不另加一张卡：卡一冒出来，下面正在点的逐级开关就被顶走 */}
      <Card
        title="防御档位"
        subtitle={`第 ${saved.revision} 版 · 更新于 ${formatDateTime(saved.updated_at)}`}
        extra={preset === null ? <Tag tone="outline">自定义</Tag> : undefined}
      >
        <SettingLines>
          <div className="pb-(--space-12)">
            <RadioCards<PresetKey | 'custom'> label="防御档位" columns={2} options={PRESET_CARDS} value={preset?.key ?? 'custom'} onChange={pickPreset} />
          </div>
        </SettingLines>
      </Card>

      <Fold title="逐级设置" hint={preset === null ? effectiveLine(form) : '总开关与 L2 到 L5 分开调'} open={advancedOpen} onToggle={setAdvancedOpen}>
        <SettingLines>
          <SettingLine label="总开关" hint="各级档位的上限">
            <ModeSwitch label="总开关" value={form.mode} onChange={(v) => set('mode', v)} />
          </SettingLine>
          {LEVELS.map((l) => {
            const effective = effectiveMode(form, l.key)
            return (
              <SettingLine
                key={l.key}
                label={
                  <span className="tag-end">
                    <span>{l.name}</span>
                    <span>{effective !== form[l.key] && <Tag tone="warn">受总开关限制，实际{MODE_LABEL[effective]}</Tag>}</span>
                  </span>
                }
                hint={l.desc}
              >
                <ModeSwitch label={l.name} value={form[l.key]} onChange={(v) => set(l.key, v)} />
              </SettingLine>
            )
          })}
        </SettingLines>
      </Fold>

      <ConfirmModal
        open={confirm.asking}
        tone={weaker ? 'danger' : 'primary'}
        title={weaker ? '调低防御档位？' : '保存防御开关？'}
        body={
          <ul className={css.changes}>
            {lines.map((l) => (
              <li key={l}>{l}</li>
            ))}
            <li className={css.changesNote}>{weaker ? '节点上的处置会立即减弱。' : '下发给全部节点，离线的上线后补发。'}</li>
          </ul>
        }
        confirmLabel="保存并下发"
        onCancel={() => confirm.settle(false)}
        onConfirm={() => confirm.settle(true)}
      />
    </>
  )
}

function ModeSwitch({ label, value, onChange }: { label: string; value: DefenseMode; onChange: (v: DefenseMode) => void }) {
  return (
    <div className="flex">
      <Segmented label={label} options={MODE_OPTIONS} value={value} onChange={onChange} />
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

  const remove = async (g: DefenseGroup) => {
    // 服务端这个接口总要读一个 JSON 请求体，不带原因就发空对象
    const body = {}
    try {
      // 路由上是 Idempotency("node_defense_group_settings_delete")，不带键会被 400 拦下
      await api.delete(`v1/node-defense/groups/${g.pool_id}`, noContent, { body, idempotencyKey: intent.keyFor({ pool_id: g.pool_id }) })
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
      title="已设的覆盖"
      extra={
        <Button size="sm" variant="secondary" onClick={() => setEditing('new')}>
          新增覆盖
        </Button>
      }
      flush
    >
      <QueryView query={groups} rows={2} isEmpty={(d) => d.length === 0} empty={<div className={css.noteQuiet}>没有覆盖，全部按全局开关运行。</div>}>
        {(list) => (
          <>
            {list.map((g) => (
              <div key={g.pool_id} className={css.row}>
                <div className={css.rowMain}>
                  <div className="tag-end">
                    <span className={css.rowTitle}>{g.pool_name}</span>
                    <span>
                      <Tag tone="neutral">{MODE_LABEL[g.mode]}</Tag>
                      {g.disabled && <Tag tone="warn">池已停用</Tag>}
                      <span className={css.noteQuiet}>第 {g.revision} 版</span>
                    </span>
                  </div>
                  <div className={css.rowDesc}>{groupSummary(g, saved)}</div>
                  {g.note !== '' && <div className={css.noteQuiet}>原因：{g.note}</div>}
                </div>
                <Menu
                  label={`${g.pool_name}的操作`}
                  triggerLabel={`${g.pool_name}的操作`}
                  triggerClassName={css.rowMenu}
                  trigger={<span aria-hidden="true">⋯</span>}
                  entries={[
                    { key: 'edit', label: '修改', disabled: g.disabled, onSelect: () => setEditing(g) },
                    { key: 'remove', label: '撤销覆盖', danger: true, onSelect: () => setRemoving(g) },
                  ]}
                />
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
      {removing !== null && <GroupRemoveDialog group={removing} onCancel={() => setRemoving(null)} onConfirm={() => void remove(removing)} />}
    </Card>
  )
}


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
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const options = pools.filter((p) => p.status !== 'disabled' && (p.id === poolID || !taken.includes(p.id))).map((p) => ({ value: p.id, label: `${p.name}（${p.nodes} 个节点）` }))

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    if (busy) return
    const built = buildGroupBody({ pool_id: poolID, form })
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
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

function GroupRemoveDialog({ group, onCancel, onConfirm }: { group: DefenseGroup; onCancel: () => void; onConfirm: () => void }) {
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
          <HoldButton onConfirm={onConfirm}>按住撤掉覆盖</HoldButton>
        </>
      }
    />
  )
}
