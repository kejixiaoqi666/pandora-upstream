import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatBytes, trimDecimals } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { HoldButton, Input, useToast } from '../../../ui'
import { endsIntent, useFailure, useIntentKey } from '../../actions'
import { okSchema, resetDoneSchema, useInvalidateUsers, type SubscriptionRow } from './queries'
import { ActionModal } from '../../kit'
import { ChangeLine } from './ChangeLine'
import { quotaTraffic, subName, trafficQuota } from './logic'
import { GiB, parseLimitGiB } from './sub-edit'
import css from './Users.module.css'

// 改上限、重置流量的原因 11-10 起选填且不再在界面上填（后端 ≤500 字，审计照写）；请求体不带 reason / note。

// ---------------------------------------------------------------------------
// 改流量上限：POST v1/subscriptions/{id}/quota
// ---------------------------------------------------------------------------
export function QuotaLimitDialog({
  subscription,
  open,
  onClose,
  onDone,
}: {
  subscription: SubscriptionRow | null
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const q = subscription ? trafficQuota(subscription.quotas) : undefined
  // null 表示还没动过：显示当前上限（GiB）
  const [draftGiB, setDraftGiB] = useState<string | null>(null)
  const limitGiB = draftGiB ?? (q && q.limit !== null ? trimDecimals(q.limit / GiB, 3) : '')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const parsed = parseLimitGiB(limitGiB)
  const next = q && !('error' in parsed) && parsed.bytes !== q.limit ? parsed.bytes : undefined

  const close = () => {
    setDraftGiB(null)
    setErrors({})
    onClose()
  }

  const submit = async () => {
    if (!subscription || !q) return
    if ('error' in parsed) return setErrors({ limit_bytes: parsed.error })

    const limit_bytes = parsed.bytes
    setBusy(true)
    try {
      await api.post(`v1/subscriptions/${encodeURIComponent(subscription.id)}/quota`, okSchema, {
        body: { metric: q.metric, period: q.period, limit_bytes },
      })
      toast('流量上限已更新')
      close()
      onDone()
    } catch (e) {
      fail(e, { fields: setErrors })
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title="改流量上限" busy={busy} confirm="确认修改" disabled={!subscription || !q} onCancel={close} onConfirm={() => void submit()}>
      {subscription && q && (
        <>
          <p className={css.dialogText}>订阅：{subName(subscription)}</p>
          <p className={css.dialogText}>
            当前上限：{q.limit === null ? '不限' : formatBytes(q.limit)} · 本期已用：{formatBytes(q.consumed)}
          </p>
          <Input
            label="新上限（GiB，留空为不限）"
            inputMode="decimal"
            value={limitGiB}
            onChange={(e) => {
              setDraftGiB(e.target.value)
              setErrors((f) => ({ ...f, limit_bytes: '' }))
            }}
            error={errors.limit_bytes || undefined}
            data-autofocus=""
          />
          {next !== undefined && (
            <ChangeLine
              label="上限"
              before={q.limit === null ? '不限' : formatBytes(q.limit)}
              after={next === null ? '不限' : formatBytes(next)}
              warning={next !== null && q.consumed >= next + quotaTraffic(q).bonus ? '改完流量就用完了，这一份会马上断网' : null}
            />
          )}
        </>
      )}
    </ActionModal>
  )
}

// ---------------------------------------------------------------------------
// 重置流量：POST v1/subscriptions/{id}/traffic-reset（幂等 traffic_manual_reset）
// ---------------------------------------------------------------------------
export function ResetTrafficDialog({
  user,
  subscription,
  onClose,
  onDone,
}: {
  user: { id: string; email: string }
  subscription: SubscriptionRow | null
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateUsers()
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const quota = subscription ? trafficQuota(subscription.quotas) : undefined
  const used = quota?.consumed

  const close = () => {
    setError(null)
    intent.reset()
    onClose()
  }

  const submit = async () => {
    if (!subscription) return
    const body = {}
    setBusy(true)
    try {
      const r = await api.post(`v1/subscriptions/${encodeURIComponent(subscription.id)}/traffic-reset`, resetDoneSchema, {
        body,
        idempotencyKey: intent.keyFor([subscription.id, body]),
      })
      intent.reset()
      toast(`已重置 ${user.email} 的${subName(subscription)}的本期流量，清零 ${formatBytes(r.freed_bytes)}`)
      void invalidate()
      close()
      onDone()
    } catch (e) {
      if (endsIntent(e)) intent.reset()
      // 422（订阅不在生效中）没有 fields，把话显示在框里
      if (isApiError(e, 'validation_failed') && Object.keys(e.fields).length === 0) setError(e.message)
      else fail(e, (f) => setError(Object.values(f)[0] ?? null))
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal
      open={subscription !== null}
      title="立即重置已用流量？"
      busy={busy}
      confirm="重置"
      tone="danger"
      holdButton={<HoldButton busy={busy} disabled={!subscription} onConfirm={() => void submit()}>按住重置</HoldButton>}
      disabled={!subscription}
      onCancel={close}
      onConfirm={() => void submit()}
    >
      {subscription && (
        <p className={css.dialogText}>
          {user.email} 的「{subName(subscription)}」已用{used !== undefined ? ` ${formatBytes(used)} ` : '的流量'}将清零。只重置这一份，会写进审计。
        </p>
      )}
      {error && (
        <p className={css.dialogText} role="alert">
          {error}
        </p>
      )}
    </ActionModal>
  )
}

