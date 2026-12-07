import { lazy, Suspense, useEffect, useRef, useState, type FormEvent } from 'react'
import { ArrowRight02Icon, Shield01Icon, ViewIcon, ViewOffSlashIcon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { z } from 'zod'
import { isChallenge, loginResultSchema, type SecondFactorChallenge } from '../core/second-factor'
import { Logo } from '../shell/Logo'
import { useRuntime } from '../shell/runtime'
import { CAPTCHA_STALE, captchaConfigSchema, useCaptcha, type CaptchaConfig } from '../ui/Captcha'
import { useToast } from '../ui/Toast'
import { usePasswordReveal } from '../ui/usePasswordReveal'
import { hasLoginErrors, loginFailure, loginTokenSchema, validateLogin, type LoginErrors } from './login-form'
import css from './LoginPage.module.css'
import { documentSiteName } from '../core/site-name'

const loginSchema = loginResultSchema(loginTokenSchema)
// 两步验证的第二步只在账号开了两步验证时才用到：拿到凭证再下载，不进登录页主包
const SecondFactorStep = lazy(() => import('./SecondFactorStep'))

const loginConfigSchema = z.object({ captcha: captchaConfigSchema })

/** 登录前读人机验证设置（GET v1/login-config，不要登录）。读失败按没开处理：真开了的话提交时后端回「人机验证未通过」，提示刷新页面。 */
function useLoginCaptchaConfig(): CaptchaConfig | null {
  const { api } = useRuntime()
  const [config, setConfig] = useState<CaptchaConfig | null>(null)
  useEffect(() => {
    const ctrl = new AbortController()
    api
      .get('v1/login-config', loginConfigSchema, { auth: false, signal: ctrl.signal })
      .then((out) => setConfig(out.captcha))
      .catch(() => undefined)
    return () => ctrl.abort()
  }, [api])
  return config
}

export function LoginPage() {
  const site = documentSiteName()
  const toast = useToast()
  const { api, tokens } = useRuntime()
  const captcha = useLoginCaptchaConfig()
  const cap = useCaptcha(captcha)

  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [errors, setErrors] = useState<LoginErrors>({})
  const [busy, setBusy] = useState(false)
  // 口令对了、账号开了两步验证：换成输动态码
  const [challenge, setChallenge] = useState<SecondFactorChallenge | null>(null)

  const emailInputRef = useRef<HTMLInputElement>(null)
  const passwordInputRef = useRef<HTMLInputElement>(null)
  // 显示 / 隐藏密码：与用户端共用同一个开关（点按钮不抢焦点、换类型后光标留在原处）
  const reveal = usePasswordReveal(passwordInputRef)

  useEffect(() => {
    document.title = `登录 · ${site} 控制台`
  }, [site])

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    const nextErrors = validateLogin(email, password)
    if (hasLoginErrors(nextErrors)) {
      setErrors(nextErrors)
      if (nextErrors.email) {
        emailInputRef.current?.focus()
      } else if (nextErrors.password) {
        passwordInputRef.current?.focus()
      }
      return
    }

    setBusy(true)
    setErrors({})

    const captchaToken = await cap.getToken('login').catch((e: unknown) => {
      setErrors({ captcha: e instanceof Error ? e.message : String(e) })
      setBusy(false)
      return null
    })
    if (captchaToken === null) return

    try {
      const body: { email: string; password: string; captcha_token?: string } = { email: email.trim(), password }
      if (captchaToken) body.captcha_token = captchaToken
      const out = await api.post('v1/auth/login', loginSchema, { auth: false, withCookies: true, body })
      if (isChallenge(out)) {
        cap.reset()
        setBusy(false)
        setChallenge(out)
        return
      }
      tokens.set(out.access_token)
      toast('登录成功，正在进入控制台')
    } catch (err) {
      // 令牌只能用一次：失败后让部件重新出题
      cap.reset()
      const failErrors = loginFailure(err)
      // 页面打开后才开了人机验证：这页没有部件、入口页 CSP 也还是旧的，只有刷新能解决
      if (failErrors.captcha && !captcha) failErrors.captcha = CAPTCHA_STALE
      setErrors(failErrors)
      setBusy(false)

      if (failErrors.email) {
        emailInputRef.current?.focus()
      } else if (failErrors.password) {
        passwordInputRef.current?.focus()
      }
    }
  }

  return (
    <div className={css.page}>
      <div className={css.card}>
        {/* 左栏：表单 */}
        <div className={css.leftSide}>
          <header className={css.brandRow}>
            <span className={css.brandLogoBox} aria-hidden="true">
              <Logo size={22} wordmark={false} />
            </span>
            <span className={css.brandName}>{site}</span>
          </header>

          <div className={css.formWrap}>
            {challenge ? (
              <Suspense fallback={null}>
                <SecondFactorStep
                  challenge={challenge}
                  onBack={(message) => {
                    setChallenge(null)
                    setPassword('')
                    setErrors(message ? { form: message } : {})
                  }}
                />
              </Suspense>
            ) : (
            <>
            <div className={css.header}>
              <h1 className={css.title}>登录 {site} 控制台</h1>
              <p className={css.subtitle}>运营、账务与节点网络，在同一张桌面上完成。</p>
            </div>

            <form className={css.form} onSubmit={submit} noValidate>
              {/* 邮箱 */}
              <div className={css.field}>
                <label htmlFor="login-email" className={css.label}>
                  管理员邮箱
                </label>
                <div className={css.inputWrap}>
                  <input
                    ref={emailInputRef}
                    id="login-email"
                    type="email"
                    autoComplete="username"
                    placeholder="admin@example.test"
                    value={email}
                    onChange={(e) => {
                      setEmail(e.target.value)
                      if (errors.email || errors.form) {
                        setErrors((prev) => ({ ...prev, email: undefined, form: undefined }))
                      }
                    }}
                    autoFocus
                    aria-invalid={Boolean(errors.email)}
                    aria-describedby={errors.email ? 'login-email-error' : undefined}
                    className={`${css.input}${errors.email ? ` ${css.inputInvalid}` : ''}`}
                  />
                </div>
                {errors.email && (
                  <span id="login-email-error" role="alert" className={css.errorText}>
                    {errors.email}
                  </span>
                )}
              </div>

              {/* 密码 */}
              <div className={css.field}>
                <label htmlFor="login-password" className={css.label}>
                  密码
                </label>
                <div className={css.inputWrap}>
                  <input
                    ref={passwordInputRef}
                    id="login-password"
                    type={reveal.type}
                    autoComplete="current-password"
                    placeholder="输入密码"
                    value={password}
                    onChange={(e) => {
                      setPassword(e.target.value)
                      if (errors.password || errors.form) {
                        setErrors((prev) => ({ ...prev, password: undefined, form: undefined }))
                      }
                    }}
                    aria-invalid={Boolean(errors.password)}
                    aria-describedby={errors.password ? 'login-password-error' : undefined}
                    className={`${css.input} ${css.inputWithToggle}${errors.password ? ` ${css.inputInvalid}` : ''}`}
                  />
                  <button {...reveal.buttonProps} className={css.togglePwBtn}>
                    <HugeiconsIcon
                      icon={reveal.shown ? ViewOffSlashIcon : ViewIcon}
                      size={16}
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </button>
                </div>
                {errors.password && (
                  <span id="login-password-error" role="alert" className={css.errorText}>
                    {errors.password}
                  </span>
                )}
              </div>

              {/* 人机验证（后台「用户 › 注册与邀请」里开了才有） */}
              {cap.element}
              {errors.captcha && (
                <span role="alert" className={css.errorText}>
                  {errors.captcha}
                </span>
              )}

              {/* 表单级错误 */}
              {errors.form && (
                <div role="alert" className={css.formError}>
                  {errors.form}
                </div>
              )}

              {/* 提交按钮 */}
              <button type="submit" disabled={busy} className={css.submitBtn}>
                {busy && <span aria-hidden="true" className={css.spinner} />}
                <span>{busy ? '正在登录…' : '登录'}</span>
                {!busy && (
                  <span className={css.arrowIcon} aria-hidden="true">
                    <HugeiconsIcon icon={ArrowRight02Icon} size={16} strokeWidth={2} />
                  </span>
                )}
              </button>
            </form>
            </>
            )}
          </div>
        </div>

        {/* 右栏：纯装饰 */}
        <aside className={css.rightSide} aria-hidden="true">
          <div className={css.decorCanvas}>
            <div className={css.decorStage}>
              {/* 4 个同心圆 */}
              <div className={`${css.ring} ${css.ring160}`} />
              <div className={`${css.ring} ${css.ring280}`} />
              <div className={`${css.ring} ${css.ring400}`} />
              <div className={`${css.ring} ${css.ring520}`} />

              {/* 虚线圆（90s 旋转） */}
              <div className={css.dashRing} />

              {/* 正中 Logo 方块 */}
              <div className={css.centerLogoBox}>
                <Logo size={36} wordmark={false} />
              </div>

              {/* 3 个浮动小标签 */}
              <div className={`${css.floatingChip} ${css.chip1}`}>
                <span className={css.chipInner}>
                  <span className={css.chipIcon}>
                    <HugeiconsIcon icon={Shield01Icon} size={13} strokeWidth={2} />
                  </span>
                  设备已识别
                </span>
              </div>
              <div className={`${css.floatingChip} ${css.chip2}`}>
                <span className={css.chipInner}>
                  <span className={css.chipIcon}>
                    <HugeiconsIcon icon={Shield01Icon} size={13} strokeWidth={2} />
                  </span>
                  登录来源可追溯
                </span>
              </div>
              <div className={`${css.floatingChip} ${css.chip3}`}>
                <span className={css.chipInner}>
                  <span className={css.chipIcon}>
                    <HugeiconsIcon icon={Shield01Icon} size={13} strokeWidth={2} />
                  </span>
                  操作全程留痕
                </span>
              </div>
            </div>
          </div>

          <div className={css.asideFooter}>
            <p className={css.asideText}>用户、套餐、订单、节点和工单都在这里。改动前看得到影响，改动后查得到记录。</p>
          </div>
        </aside>
      </div>
    </div>
  )
}
