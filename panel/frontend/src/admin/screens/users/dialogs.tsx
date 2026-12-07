import { Fragment, useState, type ReactElement, type ReactNode } from 'react'
import { isApiError } from '../../../core/api'
import { formatMoney } from '../../../core/format'
import { passwordProblem } from '../../../core/password'
import { useApi } from '../../../shell/runtime'
import { Button, HoldButton, Input, Modal, Segmented, Select, useToast } from '../../../ui'
import { endsIntent, useFailure, useIntentKey } from '../../actions'
import { balanceSchema, passwordResetSchema, revealedSchema, rotatedSchema, terminatedSchema, type UserDetail } from './api'
import { balanceCents, REASON_MIN, rotatableSubscriptions, subLabel, type BalanceDirection } from './model'
import css from './Users.module.css'

const reasonShort = (r: string) => [...r.trim()].length < REASON_MIN

/**
 * 对话框的通用骨架：进行中不可关、按钮用动词。
 * 高风险（撤销不回来、踢人下线、动钱，清单见 tests/high-risk-confirm.test.ts）的确认键用 holdButton 传一个 HoldButton，写「按住××」。
 * 提交方自己接错误、不往外抛，长按按满后会停在「完成」；这里按 busy 换一个新的，失败后复原成能再按。
 */
export function ActionModal({
  open,
  title,
  busy,
  confirm,
  tone = 'primary',
  holdButton,
  disabled = false,
  onCancel,
  onConfirm,
  children,
}: {
  open: boolean
  title: string
  busy: boolean
  confirm: string
  tone?: 'primary' | 'danger'
  holdButton?: ReactElement
  disabled?: boolean
  onCancel: () => void
  onConfirm: () => void
  children: ReactNode
}) {
  return (
    <Modal
      open={open}
      onClose={onCancel}
      dismissible={!busy}
      title={title}
      actions={
        <>
          <Button size="dialog" onClick={onCancel} disabled={busy}>
            取消
          </Button>
          {holdButton ? (
            <Fragment key={String(busy)}>{holdButton}</Fragment>
          ) : (
            <Button size="dialog" variant={tone} busy={busy} disabled={disabled} onClick={onConfirm}>
              {confirm}
            </Button>
          )}
        </>
      }
    >
      <div className={css.dialogBody}>{children}</div>
    </Modal>
  )
}

// ---------------------------------------------------------------------------
// 设新密码：POST v1/users/{id}/reset-password（无幂等）
// D-B-2 已决（5.A.2）、R101：管理员直接设新密码，不要原因、不发邮件；新密码不回显
// ---------------------------------------------------------------------------
export function ResetPasswordDialog({ user, open, onClose }: { user: UserDetail; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [password, setPassword] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const close = () => {
    setPassword('')
    setErrors({})
    onClose()
  }
  const submit = async () => {
    const local: Record<string, string> = {}
    const problem = passwordProblem(password)
    if (problem) local.password = problem
    if (Object.keys(local).length) return setErrors(local)
    setBusy(true)
    try {
      await api.post(`v1/users/${encodeURIComponent(user.id)}/reset-password`, passwordResetSchema, { body: { new_password: password } })
      toast('新密码已生效，该用户的登录会话已全部失效')
      close()
    } catch (e) {
      // 注意键名：密码策略错误在 fields.password，不是 new_password
      fail(e, setErrors)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal
      open={open}
      title="重置密码"
      busy={busy}
      confirm="设为新密码"
      // 重置会踢掉他的全部会话：长按；密码不合格时先在框里报错、长按键复原
      holdButton={
        <HoldButton
          busy={busy}
          onConfirm={async () => {
            const problem = passwordProblem(password)
            if (problem) {
              setErrors({ password: problem })
              throw new Error(problem)
            }
            await submit()
          }}
        >
          按住设为新密码
        </HoldButton>
      }
      onCancel={close}
      onConfirm={() => void submit()}
    >
      <p className={css.dialogText}>为 {user.email} 设一个新密码。生效后该用户的全部会话立即失效；新密码不会再显示，请通过安全渠道告诉用户。</p>
      <Input
        label="新密码"
        type="text"
        autoComplete="new-password"
        spellCheck={false}
        mono
        value={password}
        onChange={(e) => {
          setPassword(e.target.value)
          setErrors((f) => ({ ...f, password: '' }))
        }}
        error={errors.password || undefined}
        hint="至少 8 位，同时包含字母和数字"
        data-autofocus=""
      />
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 换发订阅链接：POST v1/subscriptions/{id}/rotate（无幂等；原因选填，11-10 起不再填，请求体 {}）
// 保留规则 2：换发的响应不回令牌，只有 user_email / old_revoked（schema 用 strict 守住）；新地址只经「复制订阅地址」取（每次记审计）
// ---------------------------------------------------------------------------
export function RotateDialog({
  user,
  subscriptionId = null,
  open,
  onClose,
  onDone,
}: {
  user: UserDetail
  /** 给了就只换发这一份（订阅表行「操作」菜单进来），不显示订阅下拉；不传保持原行为 */
  subscriptionId?: string | null
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const fixed = subscriptionId ? user.subscriptions.find((s) => s.id === subscriptionId) ?? null : null
  const choices = fixed ? [fixed] : rotatableSubscriptions(user.subscriptions)
  const [picked, setPicked] = useState<string>('')
  const [busy, setBusy] = useState(false)
  const subId = picked || choices[0]?.id || ''

  const close = () => {
    setPicked('')
    onClose()
  }
  const submit = async () => {
    if (!subId) return
    setBusy(true)
    try {
      const r = await api.post(`v1/subscriptions/${encodeURIComponent(subId)}/rotate`, rotatedSchema, { body: {} })
      toast(`已换发，已通知 ${r.user_email} 到用户端重新复制订阅地址`)
      close()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="更换订阅地址？" busy={busy} confirm="更换" tone="danger" disabled={!subId} holdButton={<HoldButton busy={busy} disabled={!subId} onConfirm={() => void submit()}>按住更换</HoldButton>} onCancel={close} onConfirm={() => void submit()}>
      <p className={css.dialogText}>换发后旧链接和用户已导入的节点立即失效（节点密码一起换），用户所有设备都要到用户端重新复制地址、在客户端重新更新一次订阅。系统会通知用户。换发后要拿新地址，在这一行的「操作」里点「复制订阅地址」，每次复制都会写进审计。这次换发也会写进审计。</p>
      {choices.length > 1 && (
        <Select label="订阅" options={choices.map((s) => ({ value: s.id, label: subLabel(s) }))} value={subId} onChange={(e) => setPicked(e.target.value)} />
      )}
      {choices.length === 1 && <p className={css.dialogText}>订阅：{subLabel(choices[0]!)}</p>}
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 终止订阅：POST v1/subscriptions/{id}/terminate（无幂等；原因选填，11-10 起不再填，请求体 {}）
// 立即到期、关闭续费窗口、吊销全部订阅链接并移出节点名单；用户账号、订单与账本都保留，不退款
// ---------------------------------------------------------------------------
export function TerminateDialog({
  user,
  subscriptionId,
  open,
  onClose,
  onDone,
}: {
  user: UserDetail
  subscriptionId: string | null
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const sub = subscriptionId ? user.subscriptions.find((s) => s.id === subscriptionId) ?? null : null
  const [busy, setBusy] = useState(false)

  const submit = async () => {
    if (!subscriptionId) return
    setBusy(true)
    try {
      await api.post(`v1/subscriptions/${encodeURIComponent(subscriptionId)}/terminate`, terminatedSchema, { body: {} })
      toast('订阅已终止')
      onClose()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="终止这份订阅？" busy={busy} confirm="终止" tone="danger" disabled={!sub} holdButton={<HoldButton busy={busy} disabled={!sub} onConfirm={() => void submit()}>按住终止</HoldButton>} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={css.dialogText}>终止后这份订阅立即到期，续费窗口关闭（之后只能重新购买），订阅链接全部失效，节点连接随之断开。用户账号、订单和账本记录都保留，不会退款。这次操作会写进审计。</p>
      {sub && <p className={css.dialogText}>订阅：{subLabel(sub)}</p>}
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 复制订阅地址：POST v1/subscriptions/{id}/reveal（不要原因，2026-11-08 用户定；写审计，无幂等）
// 保留规则 2 的唯一例外：地址只写进剪贴板，不进 query 缓存、全局 state 与日志；
// 浏览器不让写剪贴板时才临时放进本对话框的 state 里让管理员手动复制，关闭即清
// ---------------------------------------------------------------------------
export function RevealDialog({
  user,
  subscriptionId,
  open,
  onClose,
}: {
  user: UserDetail
  subscriptionId: string | null
  open: boolean
  onClose: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const target = subscriptionId ? user.subscriptions.find((s) => s.id === subscriptionId) ?? null : null
  const [busy, setBusy] = useState(false)
  const [manualUrl, setManualUrl] = useState<string | null>(null)

  const close = () => {
    setManualUrl(null)
    onClose()
  }
  const submit = async () => {
    if (!subscriptionId) return
    setBusy(true)
    try {
      const r = await api.post(`v1/subscriptions/${encodeURIComponent(subscriptionId)}/reveal`, revealedSchema, { body: {} })
      try {
        await navigator.clipboard.writeText(r.url)
        toast(`已复制 ${r.user_email} 的订阅地址，这次查看已写入审计`)
        close()
      } catch {
        setManualUrl(r.url)
        toast('浏览器不让自动复制，请在对话框里手动复制', 'danger')
      }
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  if (manualUrl !== null) {
    return (
      <ActionModal open={open} title="订阅地址" busy={false} confirm="关闭" onCancel={close} onConfirm={close}>
        <p className={css.dialogText}>这次查看已写入审计。关闭对话框后地址不会再显示。</p>
        <Input label="订阅地址" value={manualUrl} readOnly onFocus={(e) => e.target.select()} />
      </ActionModal>
    )
  }
  return (
    <ActionModal open={open} title="复制订阅地址？" busy={busy} confirm="复制" disabled={!subscriptionId} onCancel={close} onConfirm={() => void submit()}>
      <p className={css.dialogText}>
        点「复制」把这份订阅地址放进剪贴板，不用填原因。每次复制会写进审计日志（记下谁、哪一份），地址本身不入库、不入日志。
        {target ? `订阅：${subLabel(target)}` : ''}
      </p>
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 人工调账：POST v1/users/{id}/balance（幂等 admin_user_balance_adjust）
// ---------------------------------------------------------------------------
/**
 * 调整余额（12-06 对比实验：原来是「订单与余额」页签里的行内表单 + 第二个确认框，要先进详情，6 次点击、3 次跳页）：
 * 用户列表行菜单、详情页头、右栏、「订单与余额」都打开这一个弹窗；填写、看到「余额 A → B」、长按确认都在这里。
 * 「增加 / 扣减」+ 正金额（balanceCents），原因必填、用户能看到（原样进钱包「人工调整」流水，用户 10-21 定不拆字段）；
 * 已注销的只许扣减（后端 ledger 同样拦）。动钱属高风险：长按确认（12-06 xiaobai）。
 */
export function BalanceDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  // 已注销的账号后端只许扣减（线下退款后冲账、彻底删除前清零），不给「增加」
  const deductOnly = user.status === 'deleted'
  const [direction, setDirection] = useState<BalanceDirection>(deductOnly ? 'minus' : 'plus')
  const [amount, setAmount] = useState('')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const cents = balanceCents(direction, amount)

  const close = () => {
    setAmount('')
    setReason('')
    setErrors({})
    onClose()
  }
  // 长按按满后才校验与提交；不通过或失败就抛出，长按键复原成能再按
  const submit = async () => {
    const local: Record<string, string> = {}
    if (cents === null) local.amount = '请填写大于 0 的金额，最多两位小数'
    if (reasonShort(reason)) local.reason = `原因至少 ${REASON_MIN} 个字`
    if (cents === null || Object.keys(local).length) {
      setErrors(local)
      throw new Error('invalid')
    }
    const body = { amount: cents, reason: reason.trim() }
    setBusy(true)
    try {
      const r = await api.post(`v1/users/${encodeURIComponent(user.id)}/balance`, balanceSchema, { body, idempotencyKey: intent.keyFor([user.id, body]) })
      intent.reset()
      toast(`余额已调整为 ${formatMoney(r.balance)}`)
      onDone()
      close()
    } catch (e) {
      if (endsIntent(e)) intent.reset()
      // 金额为 0 的 422 没有 fields；409 余额不足扣减
      if (isApiError(e, 'validation_failed') && Object.keys(e.fields).length === 0) setErrors({ amount: e.message })
      else fail(e, setErrors)
      throw e
    } finally {
      setBusy(false)
    }
  }

  const minus = direction === 'minus'
  return (
    <ActionModal
      open={open}
      title={`调整 ${user.email} 的余额`}
      busy={busy}
      confirm="调整"
      tone={minus ? 'danger' : 'primary'}
      holdButton={
        <HoldButton busy={busy} variant={minus ? 'danger' : 'primary'} onConfirm={submit}>
          {minus ? '按住扣减' : '按住增加'}
        </HoldButton>
      }
      onCancel={close}
      onConfirm={() => void submit().catch(() => {})}
    >
      {deductOnly ? (
        <p className={css.dialogText}>账号已注销，只能扣减。</p>
      ) : (
        <Segmented
          size="sm"
          label="调整方向"
          options={[
            { value: 'plus', label: '增加' },
            { value: 'minus', label: '扣减' },
          ]}
          value={direction}
          onChange={setDirection}
        />
      )}
      <Input
        label="金额" suffix="元"
        inputMode="decimal"
        value={amount}
        onChange={(e) => {
          setAmount(e.target.value)
          setErrors((f) => ({ ...f, amount: '' }))
        }}
        error={errors.amount || undefined}
        data-autofocus=""
      />
      {/* 原因原样显示在用户钱包的「人工调整」流水里（用户 10-21 定：不拆字段，标签写明） */}
      <Input
        label="原因（用户能看到）"
        value={reason}
        onChange={(e) => {
          setReason(e.target.value)
          setErrors((f) => ({ ...f, reason: '' }))
        }}
        error={errors.reason || undefined}
      />
      <p className={css.dialogText}>
        余额 {formatMoney(user.balance)} → <b>{formatMoney(user.balance + (cents ?? 0))}</b>
      </p>
    </ActionModal>
  )
}
