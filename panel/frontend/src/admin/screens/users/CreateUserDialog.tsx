// 新建用户：POST v1/users（幂等 user_admin_create）。指定邮箱与初始密码，可选用户组；不带套餐，建好直接进详情去开单

import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Select, useToast } from '../../../ui'
import { endsIntent, useFailure, useIntentKey } from '../../actions'
import { createdUserSchema, useInvalidateUsers, useUserGroups } from './queries'
import { assignableGroups, groupOptionLabel } from './groups'
import { createUserProblems, randomPassword, type CreateUserForm } from './create-user'
import css from './Users.module.css'

const EMPTY: CreateUserForm = { email: '', password: '', group: '' }

// 后端 fields 的键 → 表单格
const FIELD_KEYS: Record<string, keyof CreateUserForm> = { group_id: 'group' }

export function CreateUserDialog({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (id: string) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateUsers()
  const groups = useUserGroups()
  const [form, setForm] = useState<CreateUserForm>(EMPTY)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const set = (key: keyof CreateUserForm, value: string) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }
  const close = () => {
    if (busy) return
    // 断网后没成功的那把键带着含口令的请求指纹，关窗就丢掉
    intent.reset()
    setForm(EMPTY)
    setErrors({})
    onClose()
  }
  const submit = async () => {
    const local = createUserProblems(form)
    if (Object.keys(local).length) return setErrors(local)
    const body = {
      email: form.email.trim().toLowerCase(),
      password: form.password,
      ...(form.group ? { group_id: form.group } : {}),
    }
    setBusy(true)
    try {
      const data = await api.post('v1/users', createdUserSchema, { body, idempotencyKey: intent.keyFor(body) })
      intent.reset()
      void invalidate()
      toast(`已创建 ${data.email}，初始密码请通过安全渠道告诉用户`)
      setForm(EMPTY)
      setErrors({})
      onCreated(data.id)
    } catch (e) {
      // 409：邮箱已被占用，标到邮箱格
      if (isApiError(e, 'conflict')) {
        if (endsIntent(e)) intent.reset()
        setErrors({ email: e.message })
      } else fail(e, { fields: (f) => setErrors(Object.fromEntries(Object.entries(f).map(([k, v]) => [FIELD_KEYS[k] ?? k, v]))), intent })
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal
      open={open}
      onClose={close}
      title="新建用户"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} type="submit" form="create-user-form">
            创建用户
          </Button>
        </>
      }
    >
      <form
        id="create-user-form"
        className={css.createForm}
        onSubmit={(e) => {
          e.preventDefault()
          void submit()
        }}
      >
        <Input
          label="邮箱"
          type="email"
          mono
          autoComplete="off"
          spellCheck={false}
          placeholder="name@example.com"
          value={form.email}
          error={errors.email}
          onChange={(e) => set('email', e.target.value)}
          data-autofocus=""
        />
        <div className={css.passwordRow}>
          <Input
            label="初始密码"
            type="text"
            mono
            autoComplete="new-password"
            spellCheck={false}
            value={form.password}
            error={errors.password}
            hint="至少 8 位，同时包含字母和数字"
            onChange={(e) => set('password', e.target.value)}
          />
          <Button className={css.passwordGen} onClick={() => set('password', randomPassword())}>
            随机生成
          </Button>
        </div>
        <Select
          label="用户组"
          emptyOption="未分组（默认）"
          options={assignableGroups(groups.data ?? [], form.group ? [form.group] : []).map((g) => ({ value: g.id, label: groupOptionLabel(g) }))}
          value={form.group}
          error={errors.group}
          onChange={(e) => set('group', e.target.value)}
        />
      </form>
    </Modal>
  )
}
