import { useQuery } from '@tanstack/react-query'
import { useState, useSyncExternalStore } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api-error'
import { Button } from '../ui/Button'
import { captchaConfigSchema, useCaptcha } from '../ui/Captcha'
import { Modal } from '../ui/Modal'
import { useApi } from './runtime'
import css from './ChallengeDialog.module.css'
import type { ChallengeController } from './challenge'

/** 与后端 identity 的 CaptchaActionGuard 同值：reCAPTCHA v3 的令牌带回 action，服务端要求一致 */
const CHALLENGE_ACTION = 'guard_challenge'

const configSchema = z.object({ captcha: captchaConfigSchema })

// 防御中心要求先过人机验证：弹框里渲染服务商的验证部件，通过后把令牌交给 POST v1/guard/challenge，
// 成功后这个来源在一段时间内不再被验证挡，api 客户端重放刚才被拦下的请求。两个入口共用。
export function ChallengeDialog({ controller }: { controller: ChallengeController }) {
  const open = useSyncExternalStore(controller.subscribe, controller.isPending, () => false)
  return open ? <ChallengeForm controller={controller} /> : null
}

function ChallengeForm({ controller }: { controller: ChallengeController }) {
  const api = useApi()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const config = useQuery({
    queryKey: ['guard', 'challenge'],
    queryFn: ({ signal }) => api.get('v1/guard/challenge', configSchema, { auth: false, signal }),
    staleTime: 0,
    gcTime: 0,
  })
  const captcha = useCaptcha(config.data?.captcha ?? null)

  const submit = async () => {
    setBusy(true)
    setError(null)
    try {
      const token = await captcha.getToken(CHALLENGE_ACTION)
      await api.post('v1/guard/challenge', z.undefined(), { auth: false, body: { token } })
      controller.resolve(true)
    } catch (e) {
      setError(isApiError(e) ? (e.fields.captcha ?? e.message) : e instanceof Error ? e.message : '验证失败，请重试')
      captcha.reset()
      setBusy(false)
    }
  }

  const unavailable = config.isSuccess && config.data.captcha === null
  return (
    <Modal
      open
      onClose={() => controller.resolve(false)}
      dismissible={!busy}
      eyebrow="安全验证"
      title="请先完成人机验证"
      actions={
        <>
          <Button size="dialog" onClick={() => controller.resolve(false)} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} disabled={!config.data?.captcha} onClick={() => void submit()}>
            验证并继续
          </Button>
        </>
      }
    >
      <p className={css.lead}>检测到当前网络的请求比较频繁。完成验证后，刚才的操作会自动继续。</p>
      {config.isPending && <p className={css.note}>正在加载…</p>}
      {config.isError && <p className={css.error}>验证服务暂时连不上，请稍后再试</p>}
      {unavailable && <p className={css.error}>现在不需要验证，请直接重试</p>}
      {captcha.element}
      {error && <p className={css.error}>{error}</p>}
    </Modal>
  )
}
