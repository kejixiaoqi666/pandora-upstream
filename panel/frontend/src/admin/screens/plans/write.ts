import { useCallback, useState } from 'react'
import type { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { useIntentKey } from '../../actions'
import { planResponseSchema, planSaveResponseSchema, useApplyPlan, useInvalidatePlans, type PlanDetail } from './queries'
import { useCatalogFailure } from './failure'

type Fields = Record<string, string>
type Write<S extends z.ZodType<{ plan: PlanDetail }>> = (
  method: 'put' | 'post',
  path: string,
  body: object,
  opts?: { onFields?: (f: Fields) => void },
) => Promise<z.output<S> | null>

/** 套餐写的共用流程：幂等键、写回详情缓存并失效列表、失败交给 useCatalogFailure（标表单或 Toast），失败回 null */
function usePlanRequest<S extends z.ZodType<{ plan: PlanDetail }>>(schema: S): { busy: boolean; run: Write<S> } {
  const api = useApi()
  const intent = useIntentKey()
  const fail = useCatalogFailure()
  const applyPlan = useApplyPlan()
  const invalidate = useInvalidatePlans()
  const [busy, setBusy] = useState(false)

  const run = useCallback<Write<S>>(
    async (method, path, body, opts) => {
      setBusy(true)
      const idempotencyKey = intent.keyFor([path, body])
      try {
        const res = await api[method](path, schema, { body, idempotencyKey })
        intent.reset()
        await applyPlan(res.plan)
        return res
      } catch (e) {
        fail(e, { fields: opts?.onFields, intent })
        void invalidate()
        return null
      } finally {
        setBusy(false)
      }
    },
    [api, schema, intent, fail, applyPlan, invalidate],
  )
  return { busy, run }
}

/** 列表里的写（行内销售开关、复制）：回 {plan} */
export function usePlanWrite(): {
  busy: boolean
  run: (method: 'put' | 'post', path: string, body: object, opts?: { onFields?: (f: Fields) => void }) => Promise<PlanDetail | null>
} {
  const { busy, run } = usePlanRequest(planResponseSchema)
  const runPlan = useCallback(
    async (method: 'put' | 'post', path: string, body: object, opts?: { onFields?: (f: Fields) => void }) => (await run(method, path, body, opts))?.plan ?? null,
    [run],
  )
  return { busy, run: runPlan }
}

/** 详情整张表单一次保存：PUT v1/plans/:id，回 {plan, synced_subscriptions} */
export function useSavePlan() {
  const { busy, run } = usePlanRequest(planSaveResponseSchema)
  const save = useCallback(
    (planId: string, body: object, onFields: (f: Fields) => void) => run('put', `v1/plans/${encodeURIComponent(planId)}`, body, { onFields }),
    [run],
  )
  return { busy, save }
}
