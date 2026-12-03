import { useMutation } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { useToast } from '../../../ui'
import type { HookBody } from './logic'
import { useFailure, useIntentKey, useInvalidateSystem } from './queries'
import { hookSaved, hookTested } from './schemas'

/** 保存钩子（新建 / 编辑 / 启停共用）：幂等；成功后返回响应里一次性的签名密钥 */
export function useSaveHook(onSaved: (r: { secret?: string; secret_hint?: string }, body: HookBody) => void, setErrors?: (f: Record<string, string>) => void) {
  const api = useApi()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateSystem()
  return useMutation({
    mutationFn: (body: HookBody) => api.post('v1/plugin-hooks', hookSaved, { body, idempotencyKey: intent.keyFor(body) }),
    onSuccess: (r, body) => {
      intent.reset()
      void invalidate('hooks')
      onSaved(r, body)
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })
}

/** 发送测试：给钩子发一条 panel.test 事件（不进投递记录，写一条审计）；停用的钩子也能测 */
export function useTestHook() {
  const api = useApi()
  const fail = useFailure()
  const toast = useToast()
  return useMutation({
    mutationFn: (code: string) => api.post(`v1/plugin-hooks/${encodeURIComponent(code)}/test`, hookTested),
    onSuccess: (r) => toast(`测试事件已送达：对方返回 HTTP ${r.response_code}${r.duration_ms === null ? '' : `，用时 ${r.duration_ms} ms`}`),
    onError: (e) => fail(e),
  })
}
