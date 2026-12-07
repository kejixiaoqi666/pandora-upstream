import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent, type ReactNode } from 'react'
import { isApiError } from '../core/api-error'
import { failureText } from '../core/error-ref'
import { saveFile } from '../core/download'
import { formatDateTime } from '../core/format'
import { codeProblem, normalizeCode } from '../core/second-factor'
import {
  groupSecret,
  recoveryCodesFilename,
  recoveryCodesText,
  twoFactorEnabledSchema,
  twoFactorOkSchema,
  twoFactorSetupSchema,
  twoFactorStatusSchema,
  type TwoFactorSetup,
} from '../core/two-factor'
import { useApi } from '../shell/runtime'
import { Button, Input, Modal, PasswordInput, QueryView, useToast } from '../ui'
import { CopyButton } from './kit'
import { useAdminMe } from './me'
import { useAdminSiteName } from './site'
import css from './TwoFactorDialog.module.css'

const TWO_FACTOR_KEY = ['admin', 'me', 'two-factor'] as const

/** 账户菜单「两步验证」：开启（扫码 → 输码 → 存恢复码）或关闭（密码 + 动态码）。接口同用户端：GET / POST v1/me/two-factor… */
export function TwoFactorDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return open ? <TwoFactorForm onClose={onClose} /> : null
}

type Step = { kind: 'status' } | { kind: 'setup'; setup: TwoFactorSetup } | { kind: 'codes'; codes: string[]; regenerated?: boolean } | { kind: 'disable' } | { kind: 'regenerate' }

function TwoFactorForm({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const client = useQueryClient()
  const status = useQuery({ queryKey: TWO_FACTOR_KEY, queryFn: ({ signal }) => api.get('v1/me/two-factor', twoFactorStatusSchema, { signal }) })
  const [step, setStep] = useState<Step>({ kind: 'status' })
  const refresh = () => client.invalidateQueries({ queryKey: TWO_FACTOR_KEY })

  const enabled = (codes: string[]) => {
    void refresh()
    setStep({ kind: 'codes', codes })
  }

  if (step.kind === 'setup') return <SetupStep setup={step.setup} onClose={onClose} onEnabled={enabled} />
  if (step.kind === 'codes') return <CodesStep codes={step.codes} regenerated={step.regenerated} onClose={onClose} />
  if (step.kind === 'disable') return <DisableStep onClose={onClose} onBack={() => setStep({ kind: 'status' })} onDisabled={() => void refresh()} />
  if (step.kind === 'regenerate')
    return (
      <DisableStep
        regenerate
        onClose={onClose}
        onBack={() => setStep({ kind: 'status' })}
        onDisabled={() => void refresh()}
        onRegenerated={(codes) => {
          void refresh()
          setStep({ kind: 'codes', codes, regenerated: true })
        }}
      />
    )

  return (
    <StatusStep
      onClose={onClose}
      body={
        <QueryView query={status} rows={2} empty={null} isEmpty={() => false}>
          {(s) =>
            s.enabled ? (
              <p className={css.lead}>
                已开启{s.enabled_at ? `（${formatDateTime(s.enabled_at).slice(0, 16)}）` : ''}。登录后台要再输一次手机验证器上的动态码；还剩 <b>{s.recovery_codes}</b> 个恢复码{s.recovery_codes < 3 ? '，快用完了，建议重新生成' : ''}。
              </p>
            ) : (
              <p className={css.lead}>还没开启。开启后，登录后台除了密码，还要输入手机验证器（如 Google Authenticator、1Password、微软 Authenticator）上的 6 位动态码，密码泄露了别人也登不进来。</p>
            )
          }
        </QueryView>
      }
      enabled={status.data?.enabled}
      onStart={(setup) => setStep({ kind: 'setup', setup })}
      onDisable={() => setStep({ kind: 'disable' })}
      onRegenerate={() => setStep({ kind: 'regenerate' })}
      onConflict={() => void refresh()}
    />
  )
}

function StatusStep({
  body,
  enabled,
  onClose,
  onStart,
  onDisable,
  onRegenerate,
  onConflict,
}: {
  body: ReactNode
  enabled: boolean | undefined
  onClose: () => void
  onStart: (setup: TwoFactorSetup) => void
  onDisable: () => void
  onRegenerate: () => void
  onConflict: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const start = async () => {
    setBusy(true)
    try {
      onStart(await api.post('v1/me/two-factor/setup', twoFactorSetupSchema))
    } catch (err) {
      setBusy(false)
      toast(failureText(err, '生成失败，请稍后重试'), 'danger')
      if (isApiError(err) && err.status === 409) onConflict()
    }
  }
  return (
    <Modal
      open
      onClose={onClose}
      title="两步验证"
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            关闭
          </Button>
          {enabled === false && (
            <Button size="dialog" variant="primary" busy={busy} onClick={() => void start()}>
              开始设置
            </Button>
          )}
          {enabled === true && (
            <>
              <Button size="dialog" onClick={onRegenerate}>
                重新生成恢复码
              </Button>
              <Button size="dialog" variant="danger" onClick={onDisable}>
                关闭两步验证
              </Button>
            </>
          )}
        </>
      }
    >
      {body}
    </Modal>
  )
}

function SetupStep({ setup, onClose, onEnabled }: { setup: TwoFactorSetup; onClose: () => void; onEnabled: (codes: string[]) => void }) {
  const api = useApi()
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const problem = codeProblem(code, false)
    if (problem) return setError(problem)
    setBusy(true)
    setError(null)
    try {
      const out = await api.post('v1/me/two-factor/enable', twoFactorEnabledSchema, { body: { code: normalizeCode(code) } })
      onEnabled(out.recovery_codes)
    } catch (err) {
      setBusy(false)
      // 422 的字段错误标在输入框；其余（5xx）带排障编号
      setError((isApiError(err) ? err.fields.code : undefined) ?? failureText(err, '开启失败，请稍后重试'))
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      size={480}
      title="开启两步验证"
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            确认开启
          </Button>
        </>
      }
    >
      <ol className={css.steps}>
        <li>用手机验证器扫描二维码。</li>
        <li>输入验证器上显示的 6 位动态码，确认能对上。</li>
      </ol>
      <div className={css.qrRow}>
        <img className={css.qr} src={setup.qr} width={160} height={160} alt="两步验证二维码，用验证器扫描" />
        <div className={css.manual}>
          <span className={css.manualLabel}>扫不了就手动输入密钥</span>
          <code className={css.secret}>{groupSecret(setup.secret)}</code>
          <CopyButton value={setup.secret} label="复制密钥" />
        </div>
      </div>
      <form onSubmit={submit} noValidate>
        <Input
          label="动态码"
          data-autofocus=""
          autoComplete="one-time-code"
          inputMode="numeric"
          maxLength={8}
          mono
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            setError(null)
          }}
          error={error ?? undefined}
        />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

function CodesStep({ codes, regenerated, onClose }: { codes: string[]; regenerated?: boolean; onClose: () => void }) {
  const site = useAdminSiteName()
  const email = useAdminMe().data?.email ?? ''
  const download = () => {
    const text = recoveryCodesText(site, email, codes, new Date())
    saveFile(new Blob([text], { type: 'text/plain;charset=utf-8' }), recoveryCodesFilename(site))
  }
  return (
    <Modal
      open
      onClose={onClose}
      size={480}
      title={regenerated ? '新的恢复码' : '已开启，存好恢复码'}
      actions={
        <>
          <Button size="dialog" onClick={download}>
            下载恢复码
          </Button>
          <Button size="dialog" variant="primary" onClick={onClose}>
            我已存好
          </Button>
        </>
      }
    >
      <p className={css.lead}>
        {regenerated ? '旧的恢复码已全部作废。' : ''}手机验证器不在身边时，登录可以用其中一个代替动态码，每个只能用一次。这些码只显示这一次，请下载或抄下来放在安全的地方。
      </p>
      <ul className={css.codes} aria-label="恢复码">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <div className={css.copyRow}>
        <CopyButton value={codes.join('\n')} label="复制全部恢复码" />
        <span>复制全部</span>
      </div>
    </Modal>
  )
}

/** 关闭两步验证，或重新生成恢复码（regenerate）：两者都要当前密码加一个动态码或恢复码 */
function DisableStep({
  regenerate = false,
  onClose,
  onBack,
  onDisabled,
  onRegenerated,
}: {
  regenerate?: boolean
  onClose: () => void
  onBack: () => void
  onDisabled: () => void
  onRegenerated?: (codes: string[]) => void
}) {
  const api = useApi()
  const toast = useToast()
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState(false)
  const [errors, setErrors] = useState<{ password?: string; code?: string }>({})
  const [busy, setBusy] = useState(false)

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const next = { password: password ? undefined : '请输入当前密码', code: codeProblem(code, recovery) ?? undefined }
    if (next.password || next.code) return setErrors(next)
    setBusy(true)
    setErrors({})
    try {
      const body = { password, code: normalizeCode(code) }
      if (regenerate) {
        const out = await api.post('v1/me/two-factor/recovery-codes', twoFactorEnabledSchema, { body })
        onRegenerated?.(out.recovery_codes)
        return
      }
      await api.post('v1/me/two-factor/disable', twoFactorOkSchema, { body })
      toast('两步验证已关闭')
      onDisabled()
      onClose()
    } catch (err) {
      setBusy(false)
      const what = regenerate ? '生成失败，请稍后重试' : '关闭失败，请稍后重试'
      if (!isApiError(err)) return setErrors({ code: what })
      if (err.fields.password || err.fields.code) return setErrors({ password: err.fields.password, code: err.fields.code })
      setErrors({ code: failureText(err, what) })
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      title={regenerate ? '重新生成恢复码' : '关闭两步验证'}
      actions={
        <>
          <Button size="dialog" onClick={onBack} disabled={busy}>
            返回
          </Button>
          <Button size="dialog" variant={regenerate ? 'primary' : 'danger'} busy={busy} onClick={() => void submit()}>
            {regenerate ? '生成新的恢复码' : '关闭两步验证'}
          </Button>
        </>
      }
    >
      <form className={css.form} onSubmit={submit} noValidate>
        <p className={css.lead}>
          {regenerate ? '生成新的 10 个恢复码，旧的（含没用过的）全部作废，已登录的设备不受影响。' : '关闭后登录只要密码。'}要确认是你本人：输入当前密码和一个动态码。
        </p>
        <PasswordInput label="当前密码" autoComplete="current-password" data-autofocus="" value={password} onChange={(e) => setPassword(e.target.value)} error={errors.password} />
        <Input
          label={recovery ? '恢复码' : '动态码'}
          autoComplete="one-time-code"
          inputMode={recovery ? 'text' : 'numeric'}
          maxLength={recovery ? 16 : 8}
          mono
          value={code}
          onChange={(e) => setCode(e.target.value)}
          error={errors.code}
        />
        <Button
          variant="text"
          className={css.link}
          onClick={() => {
            setRecovery((r) => !r)
            setCode('')
            setErrors((e) => ({ ...e, code: undefined }))
          }}
        >
          {recovery ? '用验证器上的动态码' : '验证器不在身边？用恢复码'}
        </Button>
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}
