import { useState, type FormEvent } from 'react'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, HoldButton, Input, Modal, Select, Tag, useToast } from '../../../ui'
import { useFailure, useIntentKey, useInvalidateDefense } from './queries'
import {
  LEVEL_LABEL,
  NOTE_MAX,
  POLICY_MODES,
  buildPolicyBody,
  buildRuleBody,
  buildWriteReason,
  RISK_CONFIRM_TEXT,
  defaultTTL,
  emptyRuleForm,
  evidenceBrief,
  ttlOptions,
  ttlText,
  type PolicyForm,
  type RuleForm,
} from './rules'
import { policySchema, ruleSchema, type DefenseMode, type DefensePolicy, type DefenseRule } from './schemas'
import { riskView } from './exempt'
import css from './defense.module.css'

const LEVEL_OPTIONS = [
  { value: '4', label: LEVEL_LABEL[4] },
  { value: '5', label: LEVEL_LABEL[5] },
]

/** 新增一条手工规则：直接生效，视为已确认 */
export function RuleModal({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState<RuleForm>(emptyRuleForm)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = <K extends keyof RuleForm>(key: K, value: RuleForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }
  const setLevel = (raw: string) => {
    const level = raw === '5' ? 5 : 4
    setForm((f) => ({ ...f, level, ttl: defaultTTL(level) }))
  }

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildRuleBody(form)
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.post('v1/node-defense/rules', ruleSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已新增规则，正在下发给节点')
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title="新增规则"
      subtitle="规则到期自动失效；与豁免重叠的地址不能封"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            新增
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Input
          label="来源地址或网段"
          placeholder="203.0.113.9"
          mono
          value={form.prefix}
          error={errors.prefix}
          hint="IPv4 最宽 /16，IPv6 最宽 /32；单个 IPv6 地址按 /64 处理；整段机房请用策略"
          onChange={(e) => set('prefix', e.target.value)}
        />
        <Select label="级别" options={LEVEL_OPTIONS} value={String(form.level)} onChange={(e) => setLevel(e.target.value)} />
        <Select label="有效期" options={ttlOptions(form.level)} value={form.ttl} error={errors.ttl} onChange={(e) => set('ttl', e.target.value)} />
        <Input label="原因" placeholder="为什么封这个来源" value={form.note} error={errors.note} hint={`选填，最多 ${NOTE_MAX} 字；会进审计`} onChange={(e) => set('note', e.target.value)} />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

/** 确认一条自动提议的 L5：可以把有效期改短；必须写确认原因 */
export function ConfirmRuleModal({ rule, onClose }: { rule: DefenseRule; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const options = ttlOptions(5)
  const initial = options.some((o) => o.value === String(rule.ttl_seconds)) ? String(rule.ttl_seconds) : defaultTTL(5)
  const [ttl, setTtl] = useState(initial)
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async () => {
    const built = buildWriteReason(note)
    if (!built.ok) return setError(built.error)
    setBusy(true)
    const body = { ttl_seconds: Number(ttl), note: built.note }
    try {
      await api.post(`v1/node-defense/rules/${rule.id}/confirm`, ruleSchema, { body, idempotencyKey: intent.keyFor({ id: rule.id, ...body }) })
      intent.reset()
      toast('已确认，规则开始生效')
      onClose()
    } catch (e) {
      fail(e, { intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title="确认长期封禁"
      subtitle={`${rule.prefix} · ${LEVEL_LABEL[5]}`}
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            确认并生效
          </Button>
        </>
      }
    >
      <div className={css.form}>
        {evidenceBrief(rule) !== '' && <div className={css.rowDesc}>依据：{evidenceBrief(rule)}（30 天内被封 {rule.strikes} 次）</div>}
        <Select label="封禁时长" options={options} value={ttl} onChange={(e) => setTtl(e.target.value)} />
        <Input
          label="确认原因"
          placeholder="为什么确认长期封禁"
          value={note}
          error={error}
          hint={`选填，最多 ${NOTE_MAX} 字`}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
        <div className={css.noteQuiet}>提议默认 {ttlText(rule.ttl_seconds)}；从确认这一刻起算，到期自动解除。</div>
      </div>
    </Modal>
  )
}

/** 撤销一条生效中的规则，或驳回一条待确认的提议：原因选填，写了进审计 */
export function RevokeRuleModal({ rule, onClose }: { rule: DefenseRule; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const pending = rule.status === 'pending'
  // 长按按满后执行；不通过校验或失败就抛出，让长按键复原
  const revoke = async () => {
    const built = buildWriteReason(note)
    if (!built.ok) {
      setError(built.error)
      throw new Error(built.error)
    }
    const body = { note: built.note }
    try {
      await api.delete(`v1/node-defense/rules/${rule.id}`, noContent, { body, idempotencyKey: intent.keyFor({ id: rule.id, ...body }) })
      intent.reset()
      toast(pending ? '已驳回提议' : '已撤销规则，节点会很快放行')
      onClose()
    } catch (e) {
      fail(e, { intent })
      throw e
    } finally {
      void invalidate()
    }
  }
  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title={pending ? '驳回这条提议？' : '撤销这条规则？'}
      subtitle={`${rule.prefix} · ${LEVEL_LABEL[rule.level]}`}
      size={480}
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            取消
          </Button>
          <HoldButton onConfirm={revoke}>{pending ? '按住驳回' : '按住撤销'}</HoldButton>
        </>
      }
    >
      <div className={css.form}>
        <div className={css.rowDesc}>
          {pending ? '驳回后不会生效；该来源再次达到阈值时系统会重新提议。' : '撤销后下一版规则包里不再有它，节点收到后立即放行。'}
        </div>
        <Input
          label="原因"
          placeholder={pending ? '为什么驳回' : '为什么撤销'}
          value={note}
          error={error}
          hint={`选填，最多 ${NOTE_MAX} 字；会进审计`}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
      </div>
    </Modal>
  )
}

/**
 * 一次驳回全部待确认的提议：只做驳回、不提供批量确认——长期封禁必须有人看过证据。
 * 后端没有批量接口，逐条发（每条自己的幂等键）；驳回的来源再次达到阈值时系统会重新提议。
 */
export function RejectAllModal({ rules, onClose }: { rules: DefenseRule[]; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateDefense()
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const run = async () => {
    const built = buildWriteReason(note)
    if (!built.ok) return setError(built.error)
    setBusy(true)
    let done = 0
    try {
      for (const r of rules) {
        await api.delete(`v1/node-defense/rules/${r.id}`, noContent, { body: { note: built.note }, idempotencyKey: crypto.randomUUID() })
        done += 1
      }
      toast(`已驳回 ${done} 条提议`)
      onClose()
    } catch (e) {
      if (done > 0) toast(`已驳回 ${done} 条，其余没成功`)
      fail(e)
    } finally {
      setBusy(false)
      void invalidate()
    }
  }
  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title={`驳回全部 ${rules.length} 条提议？`}
      size={480}
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="danger" busy={busy} onClick={() => void run()}>
            全部驳回
          </Button>
        </>
      }
    >
      <div className={css.form}>
        <div className={css.rowDesc}>驳回后都不会生效；这些来源再次达到阈值时系统会重新提议。想封哪几个，请先逐条「确认」，再来驳回其余的。</div>
        <Input
          label="原因"
          placeholder="为什么驳回"
          value={note}
          error={error}
          hint={`选填，最多 ${NOTE_MAX} 字；会进审计`}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
      </div>
    </Modal>
  )
}

/** 改「国内机房」策略的模式：原因选填；切到强制执行按误判回放的风险等级确认（门禁没过也能开） */
export function PolicyModal({ policy, onClose }: { policy: DefensePolicy; onClose: () => void }) {
  return <PolicyDialog title="修改国内机房策略" mode={policy.mode} gate={policy} onClose={onClose} />
}

/** 改「外部情报灰名单」策略的模式：只降级不封禁，所以没有误判回放门禁；但旧版节点不认识灰名单规则，开之前要先升级节点 */
export function GreylistModal({ mode, onClose }: { mode: DefenseMode; onClose: () => void }) {
  return <PolicyDialog title="修改外部情报灰名单策略" mode={mode} greylist onClose={onClose} />
}

interface PolicyDialogProps {
  title: string
  mode: DefenseMode
  /** 国内机房策略才有误判回放门禁 */
  gate?: DefensePolicy
  greylist?: boolean
  onClose: () => void
}

function PolicyDialog({ title, mode, gate, greylist, onClose }: PolicyDialogProps) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState<PolicyForm>({ mode, note: '', ack: false, confirm: '' })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  // 门禁没过也能手动开，按风险等级确认（rules.ts 的 buildPolicyBody、Go 的 checkEnforceAck）
  const risk = gate ? Math.max(1, gate.risk_level) : undefined
  const gated = form.mode === 'enforce' && risk !== undefined && risk > 1
  const view = risk !== undefined ? riskView(risk) : undefined

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildPolicyBody(form, { mode }, greylist ? 'greylist' : undefined, risk)
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.put('v1/node-defense/policy', policySchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已修改策略，正在重新下发')
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title={title}
      subtitle={gated && risk !== undefined && risk >= 3 ? '改动进审计，必须写原因' : '改动进审计，原因选填'}
      size={520}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant={gated && risk !== undefined && risk >= 3 ? 'danger' : 'primary'} busy={busy} onClick={() => void submit()}>
            {gated ? '仍然开启' : '保存'}
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Select
          label="模式"
          options={POLICY_MODES.map((m) => ({ value: m.value, label: m.label }))}
          value={form.mode}
          error={errors.mode}
          onChange={(e) => {
            const mode = e.target.value as PolicyForm['mode']
            setForm((f) => ({ ...f, mode }))
            setErrors((x) => ({ ...x, mode: '' }))
          }}
        />
        {gated && gate && view && risk !== undefined && (
          <div className={risk >= 3 ? css.noteWarn : css.noteQuiet} role="alert">
            <p className={css.riskHead}>
              <Tag tone={view.tone}>
                {risk} 级 · {view.label}
              </Tag>
              门禁还没通过，可以手动开，但要确认风险
            </p>
            <p>{view.body}</p>
            {gate.gate_reasons.length > 0 && <p>没通过的原因：{gate.gate_reasons.join('；')}</p>}
          </div>
        )}
        {gated && (
          <div>
            <Checkbox
              label="我已了解风险，确认要开启"
              checked={form.ack ?? false}
              aria-invalid={errors.ack ? true : undefined}
              onChange={(e) => {
                const ack = e.target.checked
                setForm((f) => ({ ...f, ack }))
                setErrors((x) => ({ ...x, ack: '' }))
              }}
            />
            {errors.ack && (
              <p className={css.ackError} role="alert">
                {errors.ack}
              </p>
            )}
          </div>
        )}
        {greylist && (
          <div className={css.noteQuiet}>
            灰名单只会把未认证的来源降到 L2 / L3，不会丢弃连接。开启前请先把所有节点升级到支持灰名单的版本：旧版节点不认识这类规则，会拒收整个规则包。建议先开“仅观察”，看“本来会降级”的次数合理再强制执行。
          </div>
        )}
        <Input
          label="原因"
          placeholder="为什么改"
          value={form.note}
          error={errors.note}
          hint={gated && risk !== undefined && risk >= 3 ? `必填，最多 ${NOTE_MAX} 字；会进审计` : `选填，最多 ${NOTE_MAX} 字`}
          onChange={(e) => {
            setForm((f) => ({ ...f, note: e.target.value }))
            setErrors((x) => ({ ...x, note: '' }))
          }}
        />
        {gated && risk !== undefined && risk >= 4 && (
          <Input
            label={`输入「${RISK_CONFIRM_TEXT}」`}
            placeholder={RISK_CONFIRM_TEXT}
            value={form.confirm ?? ''}
            error={errors.confirm_text}
            autoComplete="off"
            onChange={(e) => {
              const confirm = e.target.value
              setForm((f) => ({ ...f, confirm }))
              setErrors((x) => ({ ...x, confirm_text: '' }))
            }}
          />
        )}
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}
