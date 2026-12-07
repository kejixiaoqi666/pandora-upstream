import { useRef, useState, type FormEvent } from 'react'
import { ArrowRight02Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { isApiError } from '../core/api-error'
import { failureText } from '../core/error-ref'
import { codeProblem, normalizeCode, SECOND_FACTOR_PATH, type SecondFactorChallenge } from '../core/second-factor'
import { useRuntime } from '../shell/runtime'
import { useToast } from '../ui/Toast'
import { loginTokenSchema } from './login-form'
import css from './LoginPage.module.css'

/**
 * 两步验证登录的第二步（账号开了两步验证、口令已对）：输入验证器上的动态码或一个恢复码。
 * 只在拿到凭证后才懒加载，不进登录页主包。凭证 5 分钟、最多试 5 次，过期或作废回 401，退回输入密码。
 */
export default function SecondFactorForm({
  challenge,
  onBack,
}: {
  challenge: SecondFactorChallenge
  /** 回到输入密码；message 是凭证过期之类的原因，显示在表单上 */
  onBack: (message?: string) => void
}) {
  const { api, tokens } = useRuntime()
  const toast = useToast()
  const [recovery, setRecovery] = useState(false)
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  const switchMode = () => {
    setRecovery((r) => !r)
    setCode('')
    setError(null)
    inputRef.current?.focus()
  }

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    const problem = codeProblem(code, recovery)
    if (problem) {
      setError(problem)
      inputRef.current?.focus()
      return
    }
    setBusy(true)
    setError(null)
    try {
      const body = { challenge: challenge.challenge, code: normalizeCode(code) }
      const out = await api.post(SECOND_FACTOR_PATH, loginTokenSchema, { auth: false, withCookies: true, body })
      tokens.set(out.access_token)
      toast('登录成功，正在进入控制台')
    } catch (err) {
      setBusy(false)
      // 凭证过期、试满 5 次、两步之间改了密：只能从头登录
      if (isApiError(err) && err.status === 401) return onBack(err.message)
      // 422 的字段错误标在输入框；其余（5xx）带排障编号
      setError(isApiError(err) ? (err.fields.code ?? failureText(err, '验证失败，请稍后重试')) : failureText(err, '验证失败，请稍后重试'))
      inputRef.current?.select()
    }
  }

  return (
    <>
      <div className={css.header}>
        <h1 className={css.title}>两步验证</h1>
        <p className={css.subtitle}>
          {recovery ? '输入保存下来的一个恢复码，每个只能用一次。' : '打开手机上的验证器，输入显示的 6 位动态码。'}
        </p>
      </div>
      <form className={css.form} onSubmit={submit} noValidate>
        <div className={css.field}>
          <label htmlFor="login-code" className={css.label}>
            {recovery ? '恢复码' : '动态码'}
          </label>
          <div className={css.inputWrap}>
            <input
              ref={inputRef}
              id="login-code"
              key={recovery ? 'recovery' : 'otp'}
              autoFocus
              autoComplete="one-time-code"
              inputMode={recovery ? 'text' : 'numeric'}
              maxLength={recovery ? 16 : 8}
              spellCheck={false}
              placeholder={recovery ? 'xxxxx-xxxxx' : '6 位数字'}
              value={code}
              onChange={(e) => {
                setCode(e.target.value)
                if (error) setError(null)
              }}
              aria-invalid={Boolean(error)}
              aria-describedby={error ? 'login-code-error' : undefined}
              className={`${css.input} ${css.codeInput}${error ? ` ${css.inputInvalid}` : ''}`}
            />
          </div>
          {error && (
            <span id="login-code-error" role="alert" className={css.errorText}>
              {error}
            </span>
          )}
        </div>
        <button type="submit" disabled={busy} className={css.submitBtn}>
          {busy && <span aria-hidden="true" className={css.spinner} />}
          <span>{busy ? '正在验证…' : '验证并登录'}</span>
          {!busy && (
            <span className={css.arrowIcon} aria-hidden="true">
              <HugeiconsIcon icon={ArrowRight02Icon} size={16} strokeWidth={2} />
            </span>
          )}
        </button>
        <div className={css.stepLinks}>
          <button type="button" className={css.linkBtn} onClick={switchMode}>
            {recovery ? '用验证器上的动态码' : '验证器不在身边？用恢复码'}
          </button>
          <button type="button" className={css.linkBtn} onClick={() => onBack()}>
            重新输入密码
          </button>
        </div>
      </form>
    </>
  )
}
