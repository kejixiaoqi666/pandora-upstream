// 用户端注册（登录页切到「注册」才加载）。后台开着邮箱验证时两步：邮箱与邀请码 → 验证码与密码；关着时一步。
import { useRef, useState, type FormEvent } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api-error'
import { endsIntent } from '../core/intent'
import { passwordProblem } from '../core/password'
import { useRuntime } from '../shell/runtime'
import { type CaptchaConfig, useCaptcha } from '../ui/Captcha'
import { Input } from '../ui/Input'
import { PasswordInput } from '../ui/PasswordInput'
import { Reveal } from '../ui/Reveal'
import { useToast } from '../ui/Toast'
import { signInAfterSet, message, registerCompleteSchema, registerStartSchema } from './auth-requests'
import { CaptchaSlot, FORM, FormError, LINE, LinkButton, SubpageHead, useLeaveSignal } from './auth-ui'
import { CodeField } from './CodeField'
import { emailSupport } from './email-suffix'
import { EmailField } from './EmailField'
import { Btn } from './kit/Btn'
import { PasswordRules } from './PasswordRules'

/** 注册第 2 步带上落地时记下的来源（landing.ts 的 recordLanding，按需加载）；没有或加载不了就不带 */
const landing = () => import('./landing')
async function landingBody() {
  const source = await landing().then((m) => m.readLanding()).catch(() => null)
  return source ? { source } : {}
}

/** 一步注册被 403 拒（多半是邮箱已有账号，也可能是邀请码刚好用完）：注册过没注册过都看这一句，不透露是哪种 */
const ONE_STEP_FORBIDDEN = '没能注册。用这个邮箱注册过的话请直接登录，忘了密码点「忘记密码」；没注册过的请稍后再试。'

interface Errors {
  email?: string
  invite?: string
  code?: string
  password?: string
  captcha?: string
  form?: string
}

export default function RegisterForm({
  mode,
  initialEmail,
  invite,
  emailVerification,
  captcha,
  emailSuffixes,
  onRegistered,
}: {
  mode: 'open' | 'invite_only'
  /** 登录表单里已经输过的邮箱 */
  initialEmail: string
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
  const leaveSignal = useLeaveSignal()
  const inviteRequired = mode === 'invite_only'
  const [email, setEmail] = useState(initialEmail)
  const [inviteCode, setInviteCode] = useState(invite ?? '')
  // 选填时收成一行字，点了才出输入框；带着邀请码来的、必填的直接显示
  const [inviteShown, setInviteShown] = useState(Boolean(invite))
  const [started, setStarted] = useState<z.output<typeof registerStartSchema> | null>(null)
  const [code, setCode] = useState('')
  const [password, setPassword] = useState('')
  const [errors, setErrors] = useState<Errors>({})
  const [busy, setBusy] = useState(false)
  /** 上次提交没等到明确答复（断网、5xx）的邮箱：账号可能已经建好了 */
  const unanswered = useRef('')
  const emailRef = useRef<HTMLInputElement>(null)
  const inviteRef = useRef<HTMLInputElement>(null)
  const codeRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)

  /** 改哪一项就清哪一项的错误，别的照旧 */
  const clear = (key: keyof Errors) => setErrors((e) => (e[key] ? { ...e, [key]: undefined } : e))

  /** 第 1 步（register/start）的错误。Go 的 403 都是 forbidden、不带 fields：start 这一步只有「注册已关闭」「需要邀请码」
   *  「邀请码无效」三种，填了邀请码时就是码不对（关了注册时注册页签整个不画）；complete 回的 403 不走这里 */
  const startError = (err: unknown, hadInvite: boolean): Errors => {
    if (!isApiError(err)) return { form: '发送失败，请稍后重试' }
    const { captcha: cap, email: mail } = err.fields
    if (cap || mail) return { captcha: cap, email: mail }
    if (isApiError(err, 'forbidden') && hadInvite && !err.intercepted) {
      return { invite: mode === 'open' ? `${err.message}，清空后也可以直接注册` : err.message }
    }
    return { form: err.message }
  }

  /** 不要邮箱验证时一步做完的 complete 错误。这里的 403 几乎都是这个邮箱已经有账号（Go 故意回「注册已过期」，不说邮箱注册过没有），
   *  这张表单没发过验证码，不照搬「重新获取验证码」，换成对两种人都成立的一句 */
  const oneStepError = (err: unknown): Errors => {
    if (!isApiError(err)) return { form: '注册失败，请稍后重试' }
    if (err.fields.password) return { password: err.fields.password }
    if (isApiError(err, 'forbidden') && !err.intercepted) return { form: ONE_STEP_FORBIDDEN }
    return { form: err.message }
  }

  /** 账号已经建好：自动登录不成功也不能报「注册失败」，回登录页让他自己登 */
  const signInAfterRegister = async (registeredEmail: string) => {
    void landing().then((m) => m.clearLanding()).catch(() => {})
    const signal = leaveSignal()
    const left = await signInAfterSet(api, tokens, captcha, cap.getToken, registeredEmail, password, signal)
    if (left === null) return toast('注册成功，欢迎使用')
    if (signal.aborted) return
    // 刚注册的账号不会开着两步验证；真回了凭证也不在注册表单里接第二步，交给登录页
    onRegistered(registeredEmail, `注册成功，${typeof left === 'string' ? left : '请登录。'}`)
  }

  const finish = async (registrationToken: string, verifyCode: string) => {
    const address = email.trim()
    let registeredEmail: string
    try {
      const out = await api.post('v1/auth/register/complete', registerCompleteSchema, {
        auth: false,
        body: { registration_token: registrationToken, code: verifyCode, password, ...(await landingBody()) },
      })
      registeredEmail = out.email
    } catch (err) {
      if (!endsIntent(err)) unanswered.current = address
      else if (unanswered.current === address && isApiError(err, 'forbidden') && !err.intercepted) {
        // 上次的回包丢了、账号其实建好了，这次就会回「已过期」；重新获取也收不到验证码（已注册的邮箱不发），所以直接登录
        unanswered.current = ''
        const signal = leaveSignal()
        const left = await signInAfterSet(api, tokens, captcha, cap.getToken, address, password, signal)
        if (left === null) return toast('注册成功，欢迎使用')
        if (signal.aborted) return
        return onRegistered(address, '这个邮箱可能已经注册成功，请登录；登不上就点「忘记密码」。')
      }
      throw err
    }
    await signInAfterRegister(registeredEmail)
  }

  const start = async (event: FormEvent) => {
    event.preventDefault()
    const address = email.trim()
    const inviteText = inviteCode.trim()
    const next: Errors = {}
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(address)) next.email = '请输入有效邮箱'
    if (inviteRequired && !inviteText) next.invite = '请输入邀请码'
    if (!emailVerification) next.password = passwordProblem(password) ?? undefined
    // 不支持的后缀框下已经写着，这里只拦住、把光标带回去
    if (next.email || emailSupport(address, emailSuffixes, true).state === 'unsupported') emailRef.current?.focus()
    else if (next.invite) inviteRef.current?.focus()
    else if (next.password) passwordRef.current?.focus()
    else {
      setBusy(true)
      setErrors({})
      try {
        const captchaToken = await cap.getToken('register').catch((e: unknown) => {
          setErrors({ captcha: e instanceof Error ? e.message : String(e) })
          return null
        })
        if (captchaToken === null) return
        const body: { email: string; invite_code?: string; captcha_token?: string } = { email: address }
        if (inviteText) body.invite_code = inviteText.toUpperCase()
        if (captchaToken) body.captcha_token = captchaToken
        // 第 1 步与一步注册的 complete 分开接错误：同是 403，前者才可能是邀请码不对
        let out: z.output<typeof registerStartSchema>
        try {
          out = await api.post('v1/auth/register/start', registerStartSchema, { auth: false, body })
        } catch (err) {
          cap.reset()
          return setErrors(startError(err, Boolean(inviteText)))
        }
        if (emailVerification || out.verification_required) return setStarted(out)
        try {
          await finish(out.registration_token, '')
        } catch (err) {
          cap.reset()
          setErrors(oneStepError(err))
        }
      } finally {
        setBusy(false)
      }
      return
    }
    setErrors(next)
  }

  const complete = async (event: FormEvent) => {
    event.preventDefault()
    if (!started) return
    const next: Errors = {}
    if (started.verification_required && !/^\d{6}$/.test(code)) next.code = '验证码为 6 位数字'
    next.password = passwordProblem(password) ?? undefined
    if (next.code || next.password) {
      ;(next.code ? codeRef : passwordRef).current?.focus()
      return setErrors(next)
    }
    setBusy(true)
    setErrors({})
    try {
      await finish(started.registration_token, started.verification_required ? code : '')
    } catch (err) {
      setBusy(false)
      if (isApiError(err) && err.fields.password) return setErrors({ password: err.fields.password })
      // 验证码不对是 422 fields.code；403 是这次注册已过期、要回第 1 步重新获取
      const text = (isApiError(err) && err.fields.code) || message(err, '注册失败，请稍后重试')
      setErrors(started.verification_required ? { code: text } : { form: text })
    }
  }

  const passwordField = (
    <PasswordInput
      ref={passwordRef}
      label="设置密码"
      autoComplete="new-password"
      hint={<PasswordRules password={password} />}
      value={password}
      onChange={(e) => {
        setPassword(e.target.value)
        clear('password')
      }}
      error={errors.password}
    />
  )

  if (started) {
    return (
      <div className="mt-5 animate-enter">
        {started.verification_required && (
          <SubpageHead title="输入验证码">
            已发到 <b>{email.trim()}</b>{' '}
            <LinkButton
              onClick={() => {
                setStarted(null)
                setCode('')
                setErrors({})
              }}
            >
              改邮箱或重发
            </LinkButton>
          </SubpageHead>
        )}
        <form className={FORM} onSubmit={complete} noValidate>
          {started.verification_required && (
            <CodeField
              ref={codeRef}
              label="验证码"
              value={code}
              onChange={(v) => {
                setCode(v)
                clear('code')
              }}
              onComplete={() => passwordRef.current?.focus()}
              error={errors.code}
              hint={started.dev_code ? `开发模式验证码：${started.dev_code}` : undefined}
            />
          )}
          {passwordField}
          <Btn type="submit" full busy={busy}>
            完成注册
          </Btn>
          <FormError>{errors.form}</FormError>
        </form>
      </div>
    )
  }

  return (
    <form className={FORM} onSubmit={start} noValidate>
      <EmailField
        ref={emailRef}
        value={email}
        onChange={(v) => {
          setEmail(v)
          clear('email')
        }}
        suffixes={emailSuffixes}
        error={errors.email}
      />
      {/* 一行字收起、输入框长出来，两段同时走，下面的按钮平滑让开 */}
      <div>
        <Reveal open={!inviteRequired && !inviteShown} className="flex pb-4">
          <LinkButton onClick={() => setInviteShown(true)}>有邀请码？</LinkButton>
        </Reveal>
        <Reveal open={inviteRequired || inviteShown}>
          <Input
            ref={inviteRef}
            label="邀请码"
            mono
            autoFocus={inviteShown && !invite}
            autoCapitalize="characters"
            autoComplete="off"
            spellCheck={false}
            value={inviteCode}
            onChange={(e) => {
              setInviteCode(e.target.value.toUpperCase())
              clear('invite')
            }}
            error={errors.invite}
            hint={inviteRequired ? '没有的话，向已经在用的朋友要一个' : LINE}
          />
        </Reveal>
      </div>
      {!emailVerification && passwordField}
      <CaptchaSlot element={cap.element} error={errors.captcha} />
      <Btn type="submit" full busy={busy}>
        {emailVerification ? '发送验证码' : '注册'}
      </Btn>
      <FormError>{errors.form ?? (cap.element ? undefined : errors.captcha)}</FormError>
    </form>
  )
}
