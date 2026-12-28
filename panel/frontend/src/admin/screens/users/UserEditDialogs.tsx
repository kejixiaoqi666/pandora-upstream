import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatDate } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { EmptyValue, HoldButton, Input, TextArea, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { emailSetSchema, insiderJoinedSchema, insiderRemovedSchema, okSchema, userDeletedSchema, userMailSchema, useFindUserByEmail, useInsiderMembership, type UserDetail } from './queries'
import { ActionModal } from '../../kit'
import css from './Users.module.css'

// 改邮箱、改邀请人、注销的原因 11-10 起选填且不再在界面上填（后端 ≤500 字，审计照写）；请求体不带 reason。

const EMAIL_RE = /^[^@\s]+@[^@\s]+\.[^@\s]+$/

function resetOnClose(
  onClose: () => void,
  reset: () => void,
) {
  return () => {
    reset()
    onClose()
  }
}

// ---------------------------------------------------------------------------
// 改登录邮箱：POST v1/users/{id}/email
// ---------------------------------------------------------------------------
export function EmailDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  // null 表示还没动过：显示当前邮箱（对话框常驻挂载，改完刷新后自然取新值）
  const [draft, setDraft] = useState<string | null>(null)
  const email = draft ?? user.email
  const setEmail = (v: string) => setDraft(v)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = resetOnClose(onClose, () => {
    setDraft(null)
    setErrors({})
  })

  const submit = async () => {
    const trimmed = email.trim()
    if (!EMAIL_RE.test(trimmed)) return setErrors({ email: '邮箱格式不正确' })
    setBusy(true)
    try {
      const r = await api.post(`v1/users/${encodeURIComponent(user.id)}/email`, emailSetSchema, { body: { email: trimmed } })
      toast(`登录邮箱已改为 ${r.email}`)
      close()
      onDone()
    } catch (e) {
      if (isApiError(e) && Object.keys(e.fields).length) setErrors({ ...e.fields })
      else fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="改登录邮箱" busy={busy} confirm="确认" onCancel={close} onConfirm={() => void submit()}>
      <p className={css.dialogText}>改后新邮箱为未验证状态，用户用新邮箱登录，原有登录会话全部失效；这次修改会写进审计。</p>
      <Input
        label="新邮箱"
        type="email"
        autoComplete="off"
        value={email}
        onChange={(e) => {
          setEmail(e.target.value)
          setErrors((f) => ({ ...f, email: '' }))
        }}
        error={errors.email || undefined}
        data-autofocus=""
      />
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 单独给用户发邮件：POST v1/users/{id}/mail（幂等 user_mail）。
// 是管理员对这个人说的一件具体的事，不看他的营销邮件偏好；邮件异步发送，审计只记主题长度。
// ---------------------------------------------------------------------------
export function MailDialog({ user, open, onClose }: { user: UserDetail; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = resetOnClose(onClose, () => {
    setSubject('')
    setBody('')
    setErrors({})
  })

  const submit = async () => {
    const local: Record<string, string> = {}
    if ([...subject.trim()].length < 1 || [...subject.trim()].length > 200) local.subject = '主题必填，不超过 200 字'
    if ([...body.trim()].length < 1 || [...body.trim()].length > 20000) local.body = '正文必填，不超过 20000 字'
    if (Object.keys(local).length) return setErrors(local)
    const payload = { subject: subject.trim(), body: body.trim() }
    setBusy(true)
    try {
      await api.post(`v1/users/${encodeURIComponent(user.id)}/mail`, userMailSchema, { body: payload, idempotencyKey: intent.keyFor(payload) })
      intent.reset()
      toast('邮件已排队，稍后发出')
      close()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title={`给 ${user.email} 发邮件`} busy={busy} confirm="发送" onCancel={close} onConfirm={() => void submit()}>
      <Input
        label="主题"
        value={subject}
        error={errors.subject}
        onChange={(e) => {
          setSubject(e.target.value)
          setErrors({})
        }}
        data-autofocus=""
      />
      <TextArea
        label="正文"
        rows={6}
        value={body}
        error={errors.body}
        hint="关了营销邮件也会收到；发出无法撤回"
        onChange={(e) => {
          setBody(e.target.value)
          setErrors({})
        }}
      />
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 显示名与备注：POST v1/users/{id}/note
// ---------------------------------------------------------------------------
export function NoteDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const nameInit = user.display_name ?? ''
  const noteInit = user.admin_note ?? ''
  // null 表示还没动过：显示当前值
  const [nameDraft, setNameDraft] = useState<string | null>(null)
  const [noteDraft, setNoteDraft] = useState<string | null>(null)
  const displayName = nameDraft ?? nameInit
  const adminNote = noteDraft ?? noteInit
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = resetOnClose(onClose, () => {
    setNameDraft(null)
    setNoteDraft(null)
    setErrors({})
  })

  const changed = displayName !== nameInit || adminNote !== noteInit

  const submit = async () => {
    const body: { display_name?: string; admin_note?: string } = {}
    if (displayName !== nameInit) body.display_name = displayName
    if (adminNote !== noteInit) body.admin_note = adminNote
    if (!Object.keys(body).length) return
    setBusy(true)
    try {
      await api.post(`v1/users/${encodeURIComponent(user.id)}/note`, okSchema, { body })
      toast('已保存')
      close()
      onDone()
    } catch (e) {
      fail(e, setErrors)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="显示名与备注" busy={busy} confirm="保存" disabled={!changed} onCancel={close} onConfirm={() => void submit()}>
      <Input
        label="显示名"
        value={displayName}
        maxLength={64}
        onChange={(e) => {
          setNameDraft(e.target.value)
          setErrors((f) => ({ ...f, display_name: '' }))
        }}
        error={errors.display_name || undefined}
        hint="最多 64 字"
        data-autofocus=""
      />
      <TextArea
        label="后台备注"
        rows={5}
        value={adminNote}
        maxLength={2000}
        onChange={(e) => {
          setNoteDraft(e.target.value)
          setErrors((f) => ({ ...f, admin_note: '' }))
        }}
        error={errors.admin_note || undefined}
        hint="只有后台能看到"
      />
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 改邀请人：POST v1/users/{id}/referrer
// ---------------------------------------------------------------------------
export function ReferrerDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const findUserByEmail = useFindUserByEmail()
  const [email, setEmail] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = resetOnClose(onClose, () => {
    setEmail('')
    setErrors({})
  })

  const submit = async () => {
    setBusy(true)
    try {
      const trimmed = email.trim()
      let referrer_id: string | null = null
      if (trimmed) {
        const found = await findUserByEmail(trimmed)
        if (!found) {
          setErrors({ email: '没有这个邮箱的用户' })
          setBusy(false)
          return
        }
        referrer_id = found.id
      }
      await api.post(`v1/users/${encodeURIComponent(user.id)}/referrer`, okSchema, { body: { referrer_id } })
      toast('邀请人已更新')
      close()
      onDone()
    } catch (e) {
      if (isApiError(e) && Object.keys(e.fields).length) {
        const next: Record<string, string> = { ...e.fields }
        if (next.referrer_id) {
          next.email = next.referrer_id
          delete next.referrer_id
        }
        setErrors(next)
      } else fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="改邀请人" busy={busy} confirm="确认" onCancel={close} onConfirm={() => void submit()}>
      <p className={css.dialogText}>当前邀请人：{user.referrer?.email ?? <EmptyValue />}</p>
      <p className={css.dialogText}>只影响以后订单的佣金，已记的佣金不变。不能设成他自己邀请来的人。这次修改会写进审计。</p>
      <Input
        label="新邀请人邮箱"
        type="email"
        autoComplete="off"
        value={email}
        onChange={(e) => {
          setEmail(e.target.value)
          setErrors((f) => ({ ...f, email: '' }))
        }}
        error={errors.email || undefined}
        hint="留空表示清除邀请人"
        data-autofocus=""
      />
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 注销账号：POST v1/users/{id}/delete（请求体 {}）。只留一个红按钮确认，不填原因、不抄邮箱（11-10）
// ---------------------------------------------------------------------------
/**
 * 替用户关闭两步验证：POST v1/users/{id}/two-factor/reset（无幂等，原因选填、界面不填）。
 * 给手机和恢复码都丢了的人用（用户 11-13 定）；管理员自己丢了只能在服务器上跑 pandora admin reset-2fa
 */
export function TwoFactorResetDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [busy, setBusy] = useState(false)

  const submit = async () => {
    setBusy(true)
    try {
      await api.post(`v1/users/${encodeURIComponent(user.id)}/two-factor/reset`, okSchema, { body: {} })
      toast(`已关闭 ${user.email} 的两步验证`)
      onClose()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title={`关闭 ${user.email} 的两步验证？`} busy={busy} confirm="关闭两步验证" tone="danger" holdButton={<HoldButton busy={busy} onConfirm={() => void submit()}>按住关闭两步验证</HoldButton>} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={css.dialogText}>
        关闭后 TA 登录只要密码，原来的验证器和恢复码都失效；TA 可以登录后在「账号安全」重新开启。只在确认是本人、手机和恢复码都丢了时再关。这次操作会写进审计。
      </p>
    </ActionModal>
  )
}

export function DeleteDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [busy, setBusy] = useState(false)

  const submit = async () => {
    setBusy(true)
    try {
      const r = await api.post(`v1/users/${encodeURIComponent(user.id)}/delete`, userDeletedSchema, { body: {} })
      toast(`已注销 #${r.short_id}，停掉 ${r.terminated_subscriptions} 份订阅`)
      onClose()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title={`注销 ${user.email}？`} busy={busy} confirm="注销" tone="danger" holdButton={<HoldButton busy={busy} onConfirm={() => void submit()}>按住注销</HoldButton>} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={css.dialogText}>
        将停掉全部订阅、解绑 Telegram、全部登录失效、邮箱换成占位、清掉显示名与备注、停用邀请码；冻结中与可提现的佣金作废，申请中的提现驳回（已打款、已转余额的不动）；订单、账本与审计保留。有已批准还没标记打款的提现时不能注销。<strong>不可撤销。</strong>
      </p>
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 内鬼组：先查这个账号在不在组里，不在就是「加入」，在就是「移出」。
// 加入 POST v1/guard/insider-accounts：账号照常买、续、用，订阅只下发按真线路克隆的假线路，
// 同时换掉他所有订阅的节点身份（旧真配置连不上），订阅链接不变。
// 移出 POST v1/guard/insider-accounts/{id}/remove：之后拉订阅拿到真线路，要他在客户端刷新订阅；入组、移出都留记录。
// ---------------------------------------------------------------------------
export function InsiderDialog({ user, open, onClose }: { user: UserDetail; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const membership = useInsiderMembership(user.id, open)
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = resetOnClose(onClose, () => {
    setReason('')
    setErrors({})
  })

  const member = membership.data
  const inGroup = member !== undefined && member !== null

  const submit = async () => {
    setBusy(true)
    try {
      if (inGroup) {
        const payload = { reason: reason.trim() }
        const r = await api.post(`v1/guard/insider-accounts/${encodeURIComponent(user.id)}/remove`, insiderRemovedSchema, {
          body: payload,
          idempotencyKey: intent.keyFor({ remove: user.id, ...payload }),
        })
        intent.reset()
        toast(r.removed ? '已移出内鬼组，请让他在客户端刷新订阅' : '他已经不在内鬼组里')
      } else {
        const payload = { user_id: user.id, reason: reason.trim() }
        const r = await api.post('v1/guard/insider-accounts', insiderJoinedSchema, { body: payload, idempotencyKey: intent.keyFor(payload) })
        intent.reset()
        toast(r.added ? '已加入内鬼组' : '早已在内鬼组里')
      }
      close()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
    }
  }

  const title = membership.isPending ? `${user.email} 的内鬼组状态` : inGroup ? `把 ${user.email} 移出内鬼组？` : `把 ${user.email} 加入内鬼组？`
  return (
    <ActionModal
      open={open}
      title={title}
      busy={busy}
      confirm={inGroup ? '移出内鬼组' : '加入内鬼组'}
      tone={inGroup ? 'primary' : 'danger'}
      disabled={member === undefined}
      onCancel={close}
      onConfirm={() => void submit()}
    >
      {membership.isPending && <p className={css.dialogText}>正在查询他是否在内鬼组里…</p>}
      {membership.isError && <p className={css.dialogText}>读取内鬼组失败，请关闭后重试。</p>}
      {member === null && (
        <p className={css.dialogText}>
          他仍能正常续费、购买和使用面板，但订阅里从此只有按真线路克隆的假线路（名字、数量、端口一样，地址与密钥是假的，连不上），他所有订阅的节点身份会立即换掉，订阅链接不变。之后可以再移出。
        </p>
      )}
      {inGroup && (
        <p className={css.dialogText}>
          他在 {formatDate(member.created_at)} 加入内鬼组{member.reason ? `（原因：${member.reason}）` : ''}。移出后他再拉订阅就是真线路，需要在客户端刷新一次订阅；入组与移出都会留下记录。
        </p>
      )}
      {member !== undefined && (
        <Input
          label="原因（选填）"
          value={reason}
          maxLength={200}
          onChange={(e) => {
            setReason(e.target.value)
            setErrors((f) => ({ ...f, reason: '' }))
          }}
          error={errors.reason || undefined}
        />
      )}
    </ActionModal>
  )
}
