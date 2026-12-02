import { useState, type FormEvent } from 'react'
import { isApiError } from '../../../core/api'
import { saveFile } from '../../../core/download'
import { codeProblem, normalizeCode } from '../../../core/second-factor'
import { groupSecret, recoveryCodesFilename, recoveryCodesText, type TwoFactorSetup } from '../../../core/two-factor'
import { Input, PasswordInput, QueryView, useToast } from '../../../ui'
import { Btn, LinkChip, Sheet } from '../../kit'
import { useAppearance, usePortalMe } from '../../queries'
import { copyText } from '../common/clients'
import { formatDate } from '../common/traffic'
import css from './Account.module.css'
import { useDisableTwoFactor, useEnableTwoFactor, useTwoFactor, useTwoFactorSetup } from './api'
import { failureText } from '../../../core/error-ref'

type Step = { kind: 'status' } | { kind: 'setup'; setup: TwoFactorSetup } | { kind: 'codes'; codes: string[] } | { kind: 'disable' }

/**
 * 账号安全「两步验证」弹层：开启（扫码 → 输码 → 存恢复码）或关闭（当前密码 + 动态码或恢复码）。
 * 接口与后台账户菜单同一组 v1/me/two-factor…；关掉弹层回到第一步，没输码就关掉不会开启。
 */
export function TwoFactorSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [step, setStep] = useState<Step>({ kind: 'status' })
  const close = () => {
    setStep({ kind: 'status' })
    onClose()
  }
  if (step.kind === 'setup') return <SetupStep open={open} setup={step.setup} onClose={close} onEnabled={(codes) => setStep({ kind: 'codes', codes })} />
  if (step.kind === 'codes') return <CodesStep open={open} codes={step.codes} onClose={close} />
  if (step.kind === 'disable') return <DisableStep open={open} onClose={close} onBack={() => setStep({ kind: 'status' })} />
  return <StatusStep open={open} onClose={close} onStart={(setup) => setStep({ kind: 'setup', setup })} onDisable={() => setStep({ kind: 'disable' })} />
}

function StatusStep({ open, onClose, onStart, onDisable }: { open: boolean; onClose: () => void; onStart: (s: TwoFactorSetup) => void; onDisable: () => void }) {
  const toast = useToast()
  const status = useTwoFactor()
  const setup = useTwoFactorSetup()
  const enabled = status.data?.enabled

  const start = () =>
    setup.mutate(undefined, {
      onSuccess: onStart,
      onError: (e) => {
        toast(failureText(e, '生成失败，请稍后重试'), 'danger')
        // 别的设备刚开启了：重拉状态
        if (isApiError(e) && e.status === 409) void status.refetch()
      },
    })

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="两步验证"
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            {enabled === undefined ? '关闭' : '取消'}
          </Btn>
          {enabled === false && (
            <Btn tone="hot" busy={setup.isPending} onClick={start}>
              开始设置
            </Btn>
          )}
          {enabled === true && (
            <Btn tone="danger" onClick={onDisable}>
              关闭两步验证
            </Btn>
          )}
        </>
      }
    >
      <QueryView query={status} rows={2} empty={null} isEmpty={() => false}>
        {(s) =>
          s.enabled ? (
            <p className={css.sheetLead}>
              {s.enabled_at ? `${formatDate(s.enabled_at)} 开启。` : '已开启。'}登录时除了密码，还要输入手机验证器上的动态码；还剩 <b>{s.recovery_codes}</b> 个恢复码。
            </p>
          ) : (
            <p className={css.sheetLead}>
              开启后，登录时除了密码，还要输入手机验证器（如 Google Authenticator、1Password、微软 Authenticator）上的 6 位动态码。密码被别人知道了，也登不进你的账号。
            </p>
          )
        }
      </QueryView>
    </Sheet>
  )
}

function SetupStep({ open, setup, onClose, onEnabled }: { open: boolean; setup: TwoFactorSetup; onClose: () => void; onEnabled: (codes: string[]) => void }) {
  const toast = useToast()
  const enable = useEnableTwoFactor()
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)

  const copy = async () => {
    if (await copyText(setup.secret)) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } else toast('复制失败，请手动抄下密钥', 'danger')
  }

  const submit = (event: FormEvent) => {
    event.preventDefault()
    const problem = codeProblem(code, false)
    if (problem) return setError(problem)
    setError(null)
    enable.mutate(normalizeCode(code), {
      onSuccess: (out) => onEnabled(out.recovery_codes),
      // 422 的字段错误标在输入框；其余（5xx）带排障编号
      onError: (e) => setError((isApiError(e) ? e.fields.code : undefined) ?? failureText(e, '开启失败，请稍后重试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      dismissible={!enable.isPending}
      title="开启两步验证"
      actions={
        <>
          <Btn tone="soft" onClick={onClose} disabled={enable.isPending}>
            取消
          </Btn>
          <Btn tone="hot" type="submit" form="tf-enable" busy={enable.isPending}>
            确认开启
          </Btn>
        </>
      }
    >
      <ol className={css.tfSteps}>
        <li>用手机验证器扫描下面的二维码</li>
        <li>输入验证器上显示的 6 位动态码，确认能对上</li>
      </ol>
      <div className={css.tfQr}>
        <img src={setup.qr} width={168} height={168} alt="两步验证二维码，用验证器扫描" />
      </div>
      <p className={css.tfManual}>扫不了就在验证器里手动输入密钥</p>
      <LinkChip
        className={css.qlLink}
        code={groupSecret(setup.secret)}
        action={
          <button type="button" onClick={() => void copy()}>
            {copied ? '已复制' : '复制'}
          </button>
        }
      />
      <form id="tf-enable" className={css.tfForm} onSubmit={submit} noValidate>
        <Input
          label="动态码"
          autoComplete="one-time-code"
          inputMode="numeric"
          maxLength={8}
          mono
          placeholder="6 位数字"
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            if (error) setError(null)
          }}
          error={error ?? undefined}
        />
      </form>
    </Sheet>
  )
}

function CodesStep({ open, codes, onClose }: { open: boolean; codes: string[]; onClose: () => void }) {
  const toast = useToast()
  const site = useAppearance().data?.site_name?.trim() || 'Pandora'
  const email = usePortalMe().data?.email ?? ''

  const download = () => saveFile(new Blob([recoveryCodesText(site, email, codes, new Date())], { type: 'text/plain;charset=utf-8' }), recoveryCodesFilename(site))
  const copyAll = async () => {
    if (await copyText(codes.join('\n'))) toast('已复制全部恢复码')
    else toast('复制失败，请下载或手动抄下', 'danger')
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="已开启，存好恢复码"
      actions={
        <>
          <Btn tone="soft" onClick={download}>
            下载恢复码
          </Btn>
          <Btn tone="hot" onClick={onClose}>
            我已存好
          </Btn>
        </>
      }
    >
      <p className={css.sheetLead}>手机验证器不在身边时，登录可以用其中一个代替动态码，每个只能用一次。这些码只显示这一次，请下载或抄下来放在安全的地方。</p>
      <ul className={css.tfCodes} aria-label="恢复码">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <button type="button" className={css.tfLink} onClick={() => void copyAll()}>
        复制全部
      </button>
    </Sheet>
  )
}

function DisableStep({ open, onClose, onBack }: { open: boolean; onClose: () => void; onBack: () => void }) {
  const toast = useToast()
  const email = usePortalMe().data?.email ?? ''
  const disable = useDisableTwoFactor()
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState(false)
  const [errors, setErrors] = useState<{ password?: string; code?: string }>({})

  const submit = (event: FormEvent) => {
    event.preventDefault()
    const next = { password: password ? undefined : '请输入当前密码', code: codeProblem(code, recovery) ?? undefined }
    if (next.password || next.code) return setErrors(next)
    setErrors({})
    disable.mutate(
      { password, code: normalizeCode(code) },
      {
        onSuccess: () => {
          toast('两步验证已关闭')
          onClose()
        },
        onError: (e) => {
          if (!isApiError(e)) return setErrors({ code: '关闭失败，请稍后重试' })
          if (e.fields.password || e.fields.code) return setErrors({ password: e.fields.password, code: e.fields.code })
          setErrors({ code: failureText(e, '关闭失败，请稍后重试') })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      dismissible={!disable.isPending}
      title="关闭两步验证"
      actions={
        <>
          <Btn tone="soft" onClick={onBack} disabled={disable.isPending}>
            返回
          </Btn>
          <Btn tone="danger" type="submit" form="tf-disable" busy={disable.isPending}>
            关闭两步验证
          </Btn>
        </>
      }
    >
      <p className={css.sheetLead}>关闭后登录只要密码。先确认是你本人：输入当前密码和一个动态码。</p>
      <form id="tf-disable" className={css.form} onSubmit={submit} noValidate>
        {/* 给密码管理器认账号用，不显示 */}
        <input type="email" name="username" autoComplete="username" value={email} readOnly hidden />
        <PasswordInput label="当前密码" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} error={errors.password} />
        <Input
          key={recovery ? 'recovery' : 'otp'}
          label={recovery ? '恢复码' : '动态码'}
          autoComplete="one-time-code"
          inputMode={recovery ? 'text' : 'numeric'}
          maxLength={recovery ? 16 : 8}
          spellCheck={false}
          mono
          placeholder={recovery ? 'xxxxx-xxxxx' : '6 位数字'}
          value={code}
          onChange={(e) => setCode(e.target.value)}
          error={errors.code}
        />
      </form>
      <button
        type="button"
        className={css.tfLink}
        onClick={() => {
          setRecovery((r) => !r)
          setCode('')
          setErrors((e) => ({ ...e, code: undefined }))
        }}
      >
        {recovery ? '用验证器上的动态码' : '验证器不在身边？用恢复码'}
      </button>
    </Sheet>
  )
}
