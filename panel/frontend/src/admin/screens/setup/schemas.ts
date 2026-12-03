import { z } from 'zod'

// GET v1/dashboard/setup（panel/internal/module/report/handler 的 setupResponse）：字段都无 omitempty，全部必填。
export const SETUP_LEVELS = ['required', 'recommended', 'optional'] as const
export const SETUP_STATES = ['done', 'todo', 'warn', 'unknown'] as const

export const setupItemSchema = z.object({
  key: z.string().min(1),
  level: z.enum(SETUP_LEVELS),
  title: z.string(),
  state: z.enum(SETUP_STATES),
  hint: z.string(),
  /** 后台模块与页签；tab 为空串表示模块没有页签 */
  module: z.string(),
  tab: z.string(),
})

export const setupSchema = z.object({
  items: z.array(setupItemSchema),
  done: z.number().int().nonnegative(),
  total: z.number().int().nonnegative(),
})

export type SetupItem = z.output<typeof setupItemSchema>
export type SetupList = z.output<typeof setupSchema>
