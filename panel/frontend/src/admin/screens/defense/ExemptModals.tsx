// 豁免与自有网段的添加、移除弹窗（从 ExemptTab.tsx 拆出）

import { useState, type FormEvent } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, HoldButton, Input, Modal, Select, useToast } from '../../../ui'
import { EXPIRY_OPTIONS, buildExemptionBody, buildOwnBody, buildWriteReason, emptyExemptionForm, type ExemptionForm } from './exempt'
import { useFailure, useIntentKey, useInvalidateDefense } from './queries'
import { exemptionSchema, ownSourceSchema } from './schemas'
import { noContent } from '../../../core/api'
import css from './defense.module.css'
import type { Removal } from './ExemptTab'

export function AddModal({ initialPrefix, onClose }: { initialPrefix: string; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState<ExemptionForm>({ ...emptyExemptionForm, prefix: initialPrefix })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = <K extends keyof ExemptionForm>(key: K, value: ExemptionForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildExemptionBody(form, new Date())
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.post('v1/node-defense/exemptions', exemptionSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已登记豁免')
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
      title="新增豁免"
      subtitle="命中的来源永远不会被自动封禁"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            登记
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Input
          label="网段或地址"
          placeholder="203.0.113.0/24"
          mono
          value={form.prefix}
          error={errors.prefix}
          onChange={(e) => set('prefix', e.target.value)}
        />
        <Input label="备注" placeholder="谁的出口、为什么豁免" value={form.note} error={errors.note} onChange={(e) => set('note', e.target.value)} />
        <Select label="有效期" options={EXPIRY_OPTIONS} value={form.days} onChange={(e) => set('days', e.target.value)} />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

export function OwnModal({ initialPrefix, onClose }: { initialPrefix: string; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState({ prefix: initialPrefix, note: '' })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = (key: 'prefix' | 'note', value: string) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildOwnBody(form)
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.post('v1/node-defense/own-sources', ownSourceSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已标成自己的机器')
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
      eyebrow="改动进审计"
      title="标成自己的机器"
      subtitle="只是标记，封国内机房照样会封"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            标记
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Input
          label="网段或地址"
          placeholder="203.0.113.0/24"
          mono
          value={form.prefix}
          error={errors.prefix}
          onChange={(e) => set('prefix', e.target.value)}
        />
        <Input label="备注（选填）" placeholder="哪台机器、做什么用" value={form.note} error={errors.note} onChange={(e) => set('note', e.target.value)} />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

const REMOVAL_TEXT = {
  exempt: {
    title: '删除这条豁免？',
    desc: '删除后，这个网段重新受自动规则管辖；如果里面有真用户，开启“封国内机房”的风险等级会跟着升高。',
    action: '删除',
    done: '已删除豁免',
    path: 'v1/node-defense/exemptions',
  },
  own: {
    title: '取消“自己的机器”标记？',
    desc: '取消后，这个网段里认证成功过的来源重新算作“还没登记”，开启“封国内机房”的风险等级可能升高。',
    action: '取消标记',
    done: '已取消标记',
    path: 'v1/node-defense/own-sources',
  },
} as const

export function RemoveModal({ target, onClose }: { target: Removal; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const text = REMOVAL_TEXT[target?.kind ?? 'exempt']
  const remove = async () => {
    if (!target) return
    const built = buildWriteReason(note)
    if (!built.ok) {
      setError(built.error)
      throw new Error(built.error)
    }
    const body = { note: built.note }
    try {
      await api.delete(`${text.path}/${target.id}`, noContent, { body, idempotencyKey: intent.keyFor({ kind: target.kind, id: target.id, ...body }) })
      intent.reset()
      toast(text.done)
      setNote('')
      onClose()
    } catch (e) {
      fail(e, { intent })
      // 让长按键复原，能再按
      throw e
    } finally {
      void invalidate()
    }
  }
  return (
    <Modal
      open={target !== null}
      onClose={onClose}
      eyebrow="敏感操作"
      title={text.title}
      subtitle={target ? target.label : undefined}
      size={480}
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            取消
          </Button>
          <HoldButton onConfirm={remove}>{`按住${text.action}`}</HoldButton>
        </>
      }
    >
      <div className={css.form}>
        <div className={css.rowDesc}>{text.desc}</div>
        <Input
          label="原因（选填）"
          placeholder={target?.kind === 'own' ? '为什么取消' : '为什么删除'}
          value={note}
          error={error}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
      </div>
    </Modal>
  )
}
