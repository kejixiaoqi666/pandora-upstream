import { useRef, useState, type FormEvent } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api'
import { failureText } from '../core/error-ref'
import { codeProblem, normalizeCode, SECOND_FACTOR_PATH, type SecondFactorChallenge } from '../core/second-factor'
import { useRuntime } from '../shell/runtime'
import { Input } from '../ui/Input'
import css from './AuthPage.module.css'
import { Btn } from './kit/Btn'
import { Icon } from './kit/Icon'

const tokenSchema = z.object({ access_token: z.string().min(1) })

/**
 * 两步验证登录的第二步（口令登录与邮件链接登录共用）：账号开了两步验证、第一步已过时，输入验证器上的动态码或一个恢复码。
 * 拿到凭证后才懒加载，不进登录页主包。凭证 5 分钟、最多试 5 次；过期或作废回 401，退回登录页并说明原因。
 */
export default function SecondFactorForm({ challenge, onBack }: { challenge: SecondFactorChallenge; onBack: (message?: string) => void }) {
  const { api, tokens } = useRuntime()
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
      const out = await api.post(SECOND_FACTOR_PATH, tokenSchema, { auth: false, withCookies: true, body })
      tokens.set(out.access_token)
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
      <button type="button" className={css.back} onClick={() => onBack()}>
        <Icon name="chev" size={16} />
        返回
      </button>
      <h2 className={css.h}>两步验证</h2>
      <p className={css.p}>{recovery ? '输入保存下来的一个恢复码，每个只能用一次。' : '打开手机上的验证器，输入显示的 6 位动态码。'}</p>
      <form className={css.form} onSubmit={submit} noValidate>
        <Input
          ref={inputRef}
          key={recovery ? 'recovery' : 'otp'}
          label={recovery ? '恢复码' : '动态码'}
          autoFocus
          autoComplete="one-time-code"
          inputMode={recovery ? 'text' : 'numeric'}
          maxLength={recovery ? 16 : 8}
          spellCheck={false}
          mono={recovery}
          placeholder={recovery ? 'xxxxx-xxxxx' : '6 位数字'}
          className={recovery ? undefined : css.otp}
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            if (error) setError(null)
          }}
          error={error ?? undefined}
        />
        <Btn type="submit" full busy={busy} className={css.submit}>
          验证并登录
        </Btn>
      </form>
      <div className={css.links}>
        <button type="button" className={css.linkBtn} onClick={switchMode}>
          {recovery ? '用验证器上的动态码' : '验证器不在身边？用恢复码'}
        </button>
      </div>
    </>
  )
}
