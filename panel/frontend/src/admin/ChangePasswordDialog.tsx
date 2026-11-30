import { useState, type FormEvent } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api'
import { failureText } from '../core/error-ref'
import { useRuntime } from '../shell/runtime'
import { Button, Modal, PasswordInput, useToast } from '../ui'
import css from './ChangePasswordDialog.module.css'

const changedSchema = z.object({ ok: z.literal(true) })

/** 设计稿的四段强度条：每 4 个字符一段，封顶 4。 */
export function passwordStrength(value: string): number {
  return Math.min(4, Math.floor(value.length / 4))
}

// 前端先按契约拦：后台新密码至少 12 位、同时含字母和数字（后端 identity 同样按 12 位校验，这里先拦只为少一次往返）
function validateNew(value: string): string | null {
  if (value.length < 12) return '新密码至少 12 位'
  if (!/[a-z]/i.test(value) || !/\d/.test(value)) return '新密码必须同时包含字母和数字'
  return null
}

export function ChangePasswordDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return open ? <ChangePasswordForm onClose={onClose} /> : null
}

function ChangePasswordForm({ onClose }: { onClose: () => void }) {
  const { api, tokens } = useRuntime()
  const toast = useToast()
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [errors, setErrors] = useState<{ current?: string; next?: string }>({})
  const [busy, setBusy] = useState(false)
  const score = passwordStrength(next)

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const nextError = validateNew(next)
    if (!current || nextError) {
      setErrors({ current: current ? undefined : '请输入当前密码', next: nextError ?? undefined })
      return
    }
    setBusy(true)
    setErrors({})
    try {
      await api.post('v1/me/password', changedSchema, { passwordCheck: true, body: { old_password: current, new_password: next } })
      toast('密码已更新，请用新密码重新登录')
      // 后端已在同一事务里吊销全部会话（含当前）：不再发任何请求，直接回登录页
      tokens.clear()
    } catch (err) {
      setBusy(false)
      if (!isApiError(err)) return setErrors({ next: '修改失败，请稍后重试' })
      if (err.status === 401) return setErrors({ current: err.message })
      // 新密码错误的键是 password 而不是 new_password（契约后台外壳）
      const fieldNext = err.fields.password ?? err.fields.new_password
      if (err.status === 422 || err.status === 400) {
        return setErrors({ current: err.fields.old_password, next: fieldNext ?? (err.status === 400 ? err.message : undefined) })
      }
      // 落不到字段上的（含 5xx）：服务端原话，5xx 带排障编号
      setErrors({ next: failureText(err, '修改失败，请稍后重试') })
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      title="修改我的密码"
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
      <form className={css.form} onSubmit={submit} noValidate>
        <PasswordInput
          label="当前密码"
          autoComplete="current-password"
          data-autofocus=""
          value={current}
          onChange={(e) => setCurrent(e.target.value)}
          error={errors.current}
        />
        <PasswordInput
          label="新密码"
          autoComplete="new-password"
          value={next}
          onChange={(e) => setNext(e.target.value)}
          error={errors.next}
        />
        <div className={css.bars} aria-hidden="true">
          {[0, 1, 2, 3].map((i) => (
            <span key={i} className={i < score ? (score >= 3 ? css.barStrong : css.barWeak) : css.bar} />
          ))}
        </div>
        <p className={css.hint}>至少 12 位，同时包含字母和数字。修改后所有会话（包括当前）都会登出，需要重新登录。</p>
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}
