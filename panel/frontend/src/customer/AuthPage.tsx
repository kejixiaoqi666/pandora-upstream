import { lazy, Suspense, useState, type FormEvent } from 'react'
import { isApiError } from '../core/api-error'
import type { ApiClient } from '../core/api'
import type { SecondFactorChallenge } from '../core/second-factor'
import type { TokenStore } from '../core/token'
import { useRuntime } from '../shell/runtime'
import { Input } from '../ui/Input'
import { PasswordInput } from '../ui/PasswordInput'
import { Segmented } from '../ui/Segmented'
import css from './AuthPage.module.css'
import { quickLoginTokenFromInput, readStoredInvite } from './entry-links'
import { landingUrl } from './home'
import { CAPTCHA_STALE, type CaptchaConfig, useCaptcha } from '../ui/Captcha'
import captchaCss from '../ui/Captcha.module.css'
import { MailLinkLoginForm } from './MailLinkLogin'
import { PasswordResetForm } from './PasswordReset'
import { useAppearance, useSignupConfig, useSiteConfig } from './queries'
import { SiteBrand } from './SiteBrand'
import { Btn } from './kit/Btn'
import { Icon } from './kit/Icon'
import { MAIL_FACTOR_EXPIRED, loginWithPassword, message, tokenSchema } from './auth-requests'
import { RegisterForm } from './RegisterForm'

type View = 'login' | 'reg' | 'forgot' | 'mail' | 'quick'

// 第二步的表单只有开了两步验证的账号用得到：拿到凭证后才加载，不进登录页主包
const SecondFactorForm = lazy(() => import('./SecondFactorForm'))

/** 第二步的凭证与它从哪个入口来：邮件链接的 token 在第一步已经用掉，凭证作废后只能重新要链接 */
type Factor = { challenge: SecondFactorChallenge; via: 'password' | 'mail' }

/** 登录页顶部的一次性提示：找回密码完成，或注册完成但要再过一次人机验证才能登录 */
interface LoginNotice {
  email: string
  text: string
}

export function AuthPage({
  initialTab = 'login',
  invite,
  notice,
  challenge,
}: {
  initialTab?: 'login' | 'reg' | 'mail' | 'quick'
  invite?: string | null
  notice?: string | null
  /** 邮件链接登录已过第一步、账号开了两步验证：直接进输动态码 */
  challenge?: SecondFactorChallenge | null
}) {
  const site = useSiteConfig()
  const signup = useSignupConfig()
  const appearance = useAppearance()
  const [landing] = useState(() => landingUrl())
  // 站点配置没到（加载中、失败）时不猜「开放」：注册页签照常给，但邀请码按必填，页脚不说注册开没开
  const mode = site.data?.registration_mode
  const [picked, setView] = useState<View>(initialTab)
  // 关闭注册时整个注册页签藏掉（样稿 ?reg=closed），带邀请码打开的也落到登录
  const regOpen = mode !== 'closed'
  // 两步验证第二步的凭证：有它就只画第二步，不另记一个页签；退回时带回的原因（凭证过期等）显示在登录或邮件登录表单上
  const [factor, setFactor] = useState<Factor | null>(challenge ? { challenge, via: 'mail' } : null)
  const [factorError, setFactorError] = useState<string | null>(null)
  // 口令登录进第二步时记下邮箱，退回登录表单时不用重输
  const [factorEmail, setFactorEmail] = useState('')
  const view: View | 'factor' = factor ? 'factor' : picked === 'reg' && !regOpen ? 'login' : picked
  const [done, setDone] = useState<LoginNotice | null>(null)
  const canReset = site.data?.password_reset === true
  const mailOn = signup.data?.mail_link_login === true || initialTab === 'mail'
  const loginNotice = appearance.data?.slots['customer.login.notice']

  const goView = (next: View) => {
    if (next !== 'login') setDone(null)
    setFactorError(null)
    setView(next)
  }

  // 页脚只说页面上看不出来的事：注册关着、注册要邀请码；开放注册时「注册」页签就在上面，不再说一遍
  const footText = mode === 'closed' ? '注册已关闭' : mode === 'invite_only' ? '注册需要邀请码' : null

  return (
    <div className={css.page}>
      <div className={css.au}>
        <div className={css.brand}>
          <SiteBrand size={30} withTagline href={landing ?? undefined} />
        </div>
        {loginNotice && (
          <div className={css.notice}>
            <span className={css.noticeTag}>公告</span>
            {/* 插槽 HTML 由服务端按白名单净化后下发 */}
            <div className={css.noticeBody} dangerouslySetInnerHTML={{ __html: loginNotice }} />
          </div>
        )}
        <div className={css.card}>
          {regOpen && (view === 'login' || view === 'reg') && (
            <Segmented
              label="登录或注册"
              options={[{ value: 'login' as const, label: '登录' }, { value: 'reg' as const, label: '注册' }]}
              value={view === 'reg' ? 'reg' : 'login'}
              onChange={(v) => goView(v)}
              className={css.tabs}
            />
          )}
          {view === 'login' && (
            <>
              {done && (
                <p className={css.ok} role="status">
                  {done.text}
                </p>
              )}
              <LoginForm
                key={done ? `${done.text}:${done.email}` : 'login'}
                initialEmail={done?.email ?? factorEmail}
                initialError={factorError}
                captcha={signup.data?.captcha ?? null}
                onChallenge={(c, email) => {
                  setFactorError(null)
                  setFactorEmail(email)
                  setFactor({ challenge: c, via: 'password' })
                }}
                canReset={canReset}
                mailOn={mailOn}
                onForgot={() => goView('forgot')}
                onMail={() => goView('mail')}
                onQuick={() => goView('quick')}
              />
            </>
          )}
          {view === 'reg' && (
            <RegisterForm
              mode={mode === 'open' ? 'open' : 'invite_only'}
              invite={invite ?? readStoredInvite()}
              emailVerification={site.data?.email_verification ?? true}
              captcha={signup.data?.captcha ?? null}
              emailSuffixes={signup.data?.email_suffixes ?? []}
              onRegistered={(email, text) => {
                setDone({ email, text })
                setView('login')
              }}
            />
          )}
          {view === 'forgot' && canReset && (
            <PasswordResetForm
              onCancel={() => goView('login')}
              onDone={(email) => {
                setDone({ email, text: '密码已重设，所有设备上的登录都已退出，请用新密码登录。' })
                setView('login')
              }}
            />
          )}
          {view === 'mail' && (
            <MailLinkLoginForm
              initialError={factorError ?? (initialTab === 'mail' ? (notice ?? null) : null)}
              onBack={() => goView('login')}
            />
          )}
          {view === 'quick' && (
            <QuickLoginForm initialError={initialTab === 'quick' ? (notice ?? null) : null} onBack={() => goView('login')} />
          )}
          {factor && (
            <Suspense fallback={null}>
              <SecondFactorForm
                challenge={factor.challenge}
                onBack={(reason) => {
                  setFactor(null)
                  // 邮件链接来的凭证作废：链接也已用过，落到重新要链接的表单；自己点「返回」照常回登录
                  const relink = reason !== undefined && factor.via === 'mail'
                  setFactorError(relink ? MAIL_FACTOR_EXPIRED : (reason ?? null))
                  setView(relink ? 'mail' : 'login')
                }}
              />
            </Suspense>
          )}
        </div>
        {footText && <div className={css.foot}>{footText}</div>}
      </div>
    </div>
  )
}

function LoginForm({
  initialEmail = '',
  initialError = null,
  captcha,
  onChallenge,
  canReset,
  mailOn,
  onForgot,
  onMail,
  onQuick,
}: {
  initialEmail?: string
  initialError?: string | null
  captcha: CaptchaConfig | null
  onChallenge: (c: SecondFactorChallenge, email: string) => void
  canReset: boolean
  mailOn: boolean
  onForgot: () => void
  onMail: () => void
  onQuick: () => void
}) {
  const { api, tokens } = useRuntime()
  const [email, setEmail] = useState(initialEmail)
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(initialError)
  // 人机验证的错误单独显示在验证部件下面，不与「密码不对」混成一句
  const [captchaError, setCaptchaError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const cap = useCaptcha(captcha)

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (!email.trim() || !password) return setError('请输入邮箱和密码')
    setBusy(true)
    setError(null)
    setCaptchaError(null)
    const captchaToken = await cap.getToken('login').catch((e: unknown) => {
      setBusy(false)
      setCaptchaError(e instanceof Error ? e.message : String(e))
      return null
    })
    if (captchaToken === null) return
    try {
      const c = await loginWithPassword(api, tokens, email.trim(), password, captchaToken)
      if (c) {
        cap.reset()
        onChallenge(c, email.trim())
      }
    } catch (err) {
      // 令牌只能用一次：失败后让部件重新出题
      cap.reset()
      // 页面打开后才开了人机验证：这页没有部件、入口页 CSP 也还是旧的，只有刷新能解决
      if (isApiError(err) && err.fields.captcha) setCaptchaError(captcha ? err.fields.captcha : CAPTCHA_STALE)
      else setError(message(err, '登录失败，请稍后重试'))
      setBusy(false)
    }
  }

  return (
    <>
      <form className={css.form} onSubmit={submit} noValidate>
        <Input label="邮箱" type="email" autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} />
        <div className={css.pwField}>
          <PasswordInput
            label="密码"
            autoComplete="current-password"
            value={password}
            onChange={(e) => {
              setPassword(e.target.value)
              setError(null)
            }}
            error={error ?? undefined}
          />
          {canReset && (
            <button type="button" className={css.forgot} onClick={onForgot}>
              忘记密码？
            </button>
          )}
        </div>
        {cap.element}
        {captchaError && (
          <p className={captchaCss.error} role="alert">
            {captchaError}
          </p>
        )}
        <Btn type="submit" full busy={busy} className={css.submit}>
          登录
        </Btn>
      </form>
      {/* 次级登录方式放在登录按钮下面，各自是带返回的子页 */}
      <div className={css.or}>也可以</div>
      <div className={css.alt}>
        {mailOn && (
          <Btn tone="soft" full className={css.altBtn} onClick={onMail}>
            <Icon name="mail" size={18} />
            用邮件里的链接登录
            <small>不用密码</small>
          </Btn>
        )}
        <Btn tone="soft" full className={css.altBtn} onClick={onQuick}>
          <Icon name="phone" size={18} />
          用已登录的设备登录
          <small>扫码或粘贴链接</small>
        </Btn>
      </div>
    </>
  )
}

function QuickLoginForm({ initialError, onBack }: { initialError: string | null; onBack: () => void }) {
  const { api, tokens } = useRuntime()
  const [value, setValue] = useState('')
  const [error, setError] = useState<string | null>(initialError)
  const [busy, setBusy] = useState(false)

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    const token = quickLoginTokenFromInput(value)
    if (!token) return setError('请粘贴完整的登录链接')
    setBusy(true)
    setError(null)
    try {
      await consumeQuickLogin(api, tokens, token)
    } catch (err) {
      setError(message(err, '登录失败，请稍后重试'))
      setBusy(false)
    }
  }

  return (
    <>
      <button type="button" className={css.back} onClick={onBack}>
        <Icon name="chev" size={16} />
        返回
      </button>
      <h2 className={css.h}>用已登录的设备登录</h2>
      <ol className={css.how}>
        <li>
          <span>
            在已经登录的手机或电脑上，打开<b>账号安全 → 在新设备上登录</b>，会出现一个二维码。
          </span>
        </li>
        <li>
          <span>用这台设备的相机扫码，直接就登录了。扫不了的话，把那边复制的链接粘贴到下面。</span>
        </li>
      </ol>
      <form className={css.form} onSubmit={submit} noValidate>
        <Input
          label="登录链接"
          placeholder="粘贴链接"
          mono
          autoComplete="off"
          spellCheck={false}
          value={value}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
        <Btn type="submit" full busy={busy} className={css.submit}>
          登录
        </Btn>
      </form>
    </>
  )
}

/** POST v1/auth/quick-login：令牌一次性、60 秒有效；响应不含 token_type。 */
export async function consumeQuickLogin(api: ApiClient, tokens: TokenStore, token: string): Promise<void> {
  const out = await api.post('v1/auth/quick-login', tokenSchema, { auth: false, withCookies: true, body: { token } })
  tokens.set(out.access_token)
}
