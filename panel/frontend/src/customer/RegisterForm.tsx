// 用户端注册：两步注册表单与步骤条（从 AuthPage.tsx 拆出）

import { useState, type FormEvent, type ReactNode } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api-error'
import { passwordProblem } from '../core/password'
import { useRuntime } from '../shell/runtime'
import { Input } from '../ui/Input'
import { PasswordInput } from '../ui/PasswordInput'
import { useToast } from '../ui/Toast'
import css from './AuthPage.module.css'
import { type CaptchaConfig, useCaptcha } from '../ui/Captcha'
import captchaCss from '../ui/Captcha.module.css'
import { Btn } from './kit/Btn'
import { loginWithPassword, message, registerCompleteSchema, registerStartSchema } from './auth-requests'

function RegisterSteps({ step }: { step: 1 | 2 }) {
  return (
    <ol className={css.steps}>
      <li className={step === 1 ? css.stepOn : css.stepDone}>
        <b>{step === 2 ? '✓' : '1'}</b>
        邮箱与邀请码
      </li>
      <li aria-hidden="true" className={css.stepLine} />
      <li className={step === 2 ? css.stepOn : undefined}>
        <b>2</b>
        验证与密码
      </li>
    </ol>
  )
}

export function RegisterForm({
  mode,
  invite,
  emailVerification,
  captcha,
  emailSuffixes,
  onRegistered,
}: {
  mode: 'open' | 'invite_only'
  invite: string | null
  emailVerification: boolean
  captcha: CaptchaConfig | null
  emailSuffixes: string[]
  /** 账号已建好但没能自动登录（登录要再过一次人机验证等）：回登录页，带上邮箱和一句说明 */
  onRegistered: (email: string, text: string) => void
}) {
  const { api, tokens } = useRuntime()
  const toast = useToast()
  const cap = useCaptcha(captcha)
  const inviteRequired = mode === 'invite_only'
  const [email, setEmail] = useState('')
  const [inviteCode, setInviteCode] = useState(invite ?? '')
  const [started, setStarted] = useState<z.output<typeof registerStartSchema> | null>(null)
  const [code, setCode] = useState('')
  const [password, setPassword] = useState('')
  const [errors, setErrors] = useState<{ email?: string; invite?: string; code?: string; password?: string; captcha?: string }>({})
  const [formError, setFormError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const needsCode = started ? started.verification_required : emailVerification
  const showSteps = emailVerification || (started?.verification_required ?? false)

  const emailHint =
    emailSuffixes.length > 0
      ? `可用邮箱：${emailSuffixes.slice(0, 6).join('、')}${emailSuffixes.length > 6 ? '等' : ''}`
      : undefined

  const inviteLabel: ReactNode = (
    <>
      邀请码
      <small className={css.labelNote}>{inviteRequired ? '必填，可向好友要' : '选填'}</small>
    </>
  )

  const mapStartError = (err: unknown, hadInvite: boolean) => {
    const nextErr: typeof errors = {}
    let nextForm: string | null = null
    if (isApiError(err) && err.fields.captcha) nextErr.captcha = err.fields.captcha
    // 一步注册时 complete 的密码规则错误也走这里
    if (isApiError(err) && err.fields.password) nextErr.password = err.fields.password
    if (isApiError(err) && err.fields.email) nextErr.email = err.fields.email
    else if (isApiError(err) && err.status === 403 && hadInvite) {
      nextErr.invite = mode === 'open' ? '邀请码无效，清空后也可以直接注册' : message(err, '发送失败，请稍后重试')
    } else if (!nextErr.captcha && !nextErr.password && !nextErr.email && !nextErr.invite) {
      nextForm = message(err, '发送失败，请稍后重试')
    }
    return { nextErr, nextForm }
  }

  /** 注册完成后的自动登录：v3 无感再取一次 login 令牌；v2 / Turnstile 的令牌在第 1 步已用掉，要用户再解一次，交给登录页 */
  const signInAfterRegister = async (registeredEmail: string) => {
    const needCaptcha = '注册成功，请完成人机验证后登录。'
    if (captcha && captcha.provider !== 'recaptcha_v3') return onRegistered(registeredEmail, needCaptcha)
    const captchaToken = captcha ? await cap.getToken('login').catch(() => '') : ''
    try {
      // 刚注册的账号不会开着两步验证；真回了凭证也不在注册表单里接第二步，交给登录页
      if (await loginWithPassword(api, tokens, registeredEmail, password, captchaToken)) onRegistered(registeredEmail, '注册成功，请登录。')
      else toast('注册成功，欢迎使用')
    } catch (err) {
      // 账号已经建好：自动登录不成功也不能报「注册失败」
      if (isApiError(err) && err.fields.captcha) onRegistered(registeredEmail, needCaptcha)
      else throw err
    }
  }

  const start = async (event: FormEvent) => {
    event.preventDefault()
    const next: typeof errors = {}
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email.trim())) next.email = '请输入有效邮箱'
    if (inviteRequired && !inviteCode.trim()) next.invite = '请输入邀请码'
    if (next.email || next.invite) return setErrors(next)
    setBusy(true)
    setErrors({})
    setFormError(null)
    const captchaToken = await cap.getToken('register').catch((e: unknown) => {
      setBusy(false)
      setErrors({ captcha: e instanceof Error ? e.message : String(e) })
      return null
    })
    if (captchaToken === null) return
    try {
      const body: { email: string; invite_code?: string; captcha_token?: string } = inviteCode.trim()
        ? { email: email.trim(), invite_code: inviteCode.trim().toUpperCase() }
        : { email: email.trim() }
      if (captchaToken) body.captcha_token = captchaToken
      const out = await api.post('v1/auth/register/start', registerStartSchema, { auth: false, body })
      setStarted(out)
      if (out.verification_required) toast('验证码已发送')
    } catch (err) {
      cap.reset()
      const { nextErr, nextForm } = mapStartError(err, Boolean(inviteCode.trim()))
      setErrors(nextErr)
      setFormError(nextForm)
    } finally {
      setBusy(false)
    }
  }

  const oneStepSubmit = async (event: FormEvent) => {
    event.preventDefault()
    const next: typeof errors = {}
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email.trim())) next.email = '请输入有效邮箱'
    if (inviteRequired && !inviteCode.trim()) next.invite = '请输入邀请码'
    const problem = passwordProblem(password)
    if (problem) next.password = problem
    if (next.email || next.invite || next.password) return setErrors(next)
    setBusy(true)
    setErrors({})
    setFormError(null)
    const captchaToken = await cap.getToken('register').catch((e: unknown) => {
      setBusy(false)
      setErrors({ captcha: e instanceof Error ? e.message : String(e) })
      return null
    })
    if (captchaToken === null) return
    try {
      const body: { email: string; invite_code?: string; captcha_token?: string } = inviteCode.trim()
        ? { email: email.trim(), invite_code: inviteCode.trim().toUpperCase() }
        : { email: email.trim() }
      if (captchaToken) body.captcha_token = captchaToken
      const out = await api.post('v1/auth/register/start', registerStartSchema, { auth: false, body })
      if (out.verification_required) {
        setStarted(out)
        toast('验证码已发送')
        setBusy(false)
        return
      }
      const done = await api.post('v1/auth/register/complete', registerCompleteSchema, {
        auth: false,
        body: { registration_token: out.registration_token, code: '', password },
      })
      await signInAfterRegister(done.email)
    } catch (err) {
      cap.reset()
      const { nextErr, nextForm } = mapStartError(err, Boolean(inviteCode.trim()))
      setErrors(nextErr)
      setFormError(nextForm)
      setBusy(false)
    }
  }

  const complete = async (event: FormEvent) => {
    event.preventDefault()
    if (!started) return
    const next: typeof errors = {}
    if (needsCode && !/^\d{6}$/.test(code)) next.code = '验证码为 6 位数字'
    const problem = passwordProblem(password)
    if (problem) next.password = problem
    if (next.code || next.password) return setErrors(next)
    setBusy(true)
    setErrors({})
    setFormError(null)
    try {
      const out = await api.post('v1/auth/register/complete', registerCompleteSchema, {
        auth: false,
        body: { registration_token: started.registration_token, code: needsCode ? code : '', password },
      })
      await signInAfterRegister(out.email)
    } catch (err) {
      setBusy(false)
      if (isApiError(err) && err.fields.password) return setErrors({ password: err.fields.password })
      // 验证码不对是 422 fields.code；403 是这次注册已过期、要回第 1 步重新获取
      setErrors({ code: (isApiError(err) && err.fields.code) || message(err, '注册失败，请稍后重试') })
    }
  }

  if (started) {
    return (
      <>
        {showSteps && <RegisterSteps step={2} />}
        <form className={css.form} onSubmit={complete} noValidate>
          {needsCode && (
            <>
              <p className={css.sentBox}>
                <span>
                  验证码已发送至 <b>{email.trim()}</b>
                </span>
                <button type="button" onClick={() => setStarted(null)}>
                  改邮箱
                </button>
              </p>
              <Input
                label="验证码"
                mono
                inputMode="numeric"
                autoComplete="one-time-code"
                placeholder="6 位数字"
                maxLength={6}
                className={css.otp}
                value={code}
                onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
                error={errors.code}
                hint={started.dev_code ? `开发模式验证码：${started.dev_code}` : undefined}
              />
            </>
          )}
          <PasswordInput
            label="设置密码"
            autoComplete="new-password"
            hint="至少 8 位，同时包含字母和数字"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            error={errors.password}
          />
          {formError && (
            <p className={css.formError} role="alert">
              {formError}
            </p>
          )}
          <div className={css.acts}>
            <Btn tone="soft" onClick={() => setStarted(null)} disabled={busy}>
              上一步
            </Btn>
            <Btn type="submit" grow busy={busy}>
              完成注册
            </Btn>
          </div>
        </form>
      </>
    )
  }

  if (!emailVerification) {
    return (
      <form className={css.form} onSubmit={oneStepSubmit} noValidate>
        <Input
          label="邮箱"
          type="email"
          autoComplete="email"
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          error={errors.email}
          hint={emailHint}
        />
        <Input
          label={inviteLabel}
          mono
          className={css.upper}
          value={inviteCode}
          onChange={(e) => setInviteCode(e.target.value)}
          error={errors.invite}
        />
        <PasswordInput
          label="设置密码"
          autoComplete="new-password"
          hint="至少 8 位，同时包含字母和数字"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={errors.password}
        />
        {cap.element}
        {errors.captcha && (
          <p className={captchaCss.error} role="alert">
            {errors.captcha}
          </p>
        )}
        {formError && (
          <p className={css.formError} role="alert">
            {formError}
          </p>
        )}
        <Btn type="submit" full busy={busy} className={css.submit}>
          注册
        </Btn>
      </form>
    )
  }

  return (
    <>
      <RegisterSteps step={1} />
      <form className={css.form} onSubmit={start} noValidate>
        <Input
          label="邮箱"
          type="email"
          autoComplete="email"
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          error={errors.email}
          hint={emailHint}
        />
        <Input
          label={inviteLabel}
          mono
          className={css.upper}
          value={inviteCode}
          onChange={(e) => setInviteCode(e.target.value)}
          error={errors.invite}
        />
        {cap.element}
        {errors.captcha && (
          <p className={captchaCss.error} role="alert">
            {errors.captcha}
          </p>
        )}
        {formError && (
          <p className={css.formError} role="alert">
            {formError}
          </p>
        )}
        <Btn type="submit" full busy={busy} className={css.submit}>
          发送验证码
        </Btn>
      </form>
    </>
  )
}
