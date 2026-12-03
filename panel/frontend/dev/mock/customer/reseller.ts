import type { MockModule } from '../types.ts'
import { gate } from './fixtures.ts'

// 分销中心（Go reseller handler）。用户端的分销页面在后面的批次做，假后端先只有销毁前的预估一条，
// 登录的演示账号当作 active 的分销商，名下三份固定的分销订阅，各演示一种退款情形。
// 形状照 Go destroyPreviewResponse：rule 是 flat_window（永久且不限流量的一次性套餐：激活后 7 天内全退、之后不退）
// 或 prorated（按用量折算）；refund 是整数分；window_remaining_seconds 只有 flat_window 有，prorated 为 null。

const DAY = 86400

interface DestroyPreview {
  rule: 'flat_window' | 'prorated'
  refund: number
  activation_pending: boolean
  window_remaining_seconds: number | null
}

/** 演示用的分销订阅 id → 预估（固定种子，测试直接用这几个 id）。 */
const RESELLER_DESTROY_PREVIEWS: Readonly<Record<string, DestroyPreview>> = {
  // 永久不限流量，激活第 3 天：全退，窗口还剩 4 天
  '0193a000-0000-7000-8000-00000000d001': { rule: 'flat_window', refund: 2400, activation_pending: false, window_remaining_seconds: 4 * DAY },
  // 永久不限流量，激活已过 7 天：不退
  '0193a000-0000-7000-8000-00000000d002': { rule: 'flat_window', refund: 0, activation_pending: false, window_remaining_seconds: 0 },
  // 30 天 100G，用掉一部分：按用量折算
  '0193a000-0000-7000-8000-00000000d003': { rule: 'prorated', refund: 1376, activation_pending: false, window_remaining_seconds: null },
}

export const reseller: MockModule = {
  routes: {
    'GET /v1/me/reseller/subscriptions/:id/destroy-preview': async (ctx) => {
      if (!(await gate(ctx))) return
      const p = RESELLER_DESTROY_PREVIEWS[ctx.params.id ?? '']
      if (!p) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, p)
    },
  },
}
