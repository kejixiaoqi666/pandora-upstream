// 照 Go node 的 GET /v1/subscriptions/:id/traffic：一份订阅近 31 天按日（北京时间）、近 72 小时按小时的流量，没有流量的桶补 0。
// 数据按订阅 id 与时间现算（同一个订阅同一个时刻每次一样），不存状态；字节是虚构数。

import type { MockRoute } from '../types.ts'
import type { User } from './users.ts'
import { mockNow } from '../clock.ts'

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const HOUR_MS = 3_600_000
const DAY_MS = 24 * HOUR_MS
const CST_MS = 8 * HOUR_MS
const DAYS = 31
const HOURS = 72
const MB = 1024 * 1024

/** 订阅 id → 一个稳定的小整数，让不同订阅的曲线不一样 */
function seedOf(id: string): number {
  let h = 0
  for (const c of id) h = (h * 31 + c.charCodeAt(0)) % 9973
  return h
}

/** 某个整点的流量：夜里少、白天多，隔一段时间整点没有流量 */
function hourBytes(seed: number, hourNo: number): { upload: number; download: number; billed: number } {
  const hod = hourNo % 24
  if ((hourNo + seed) % 5 === 0) return { upload: 0, download: 0, billed: 0 }
  const level = hod >= 9 && hod <= 23 ? 3 + ((hourNo * 7 + seed) % 9) : 1
  const download = level * 40 * MB + ((hourNo + seed) % 17) * MB
  const upload = Math.floor(download / 12)
  return { upload, download, billed: Math.floor((download + upload) * 1.5) }
}

export function trafficRoutes(deps: { users: User[] }): Record<string, MockRoute> {
  return {
    'GET /v1/subscriptions/:id/traffic': (ctx) => {
      const id = ctx.params.id ?? ''
      if (!UUID_RE.test(id) || !deps.users.some((u) => u.subs.some((s) => s.id === id))) {
        ctx.fail(404, 'not_found', '资源不存在或无权访问')
        return
      }
      const seed = seedOf(id)
      const now = mockNow()
      const hourNow = Math.floor(now / HOUR_MS)
      const hourly = []
      for (let i = HOURS - 1; i >= 0; i--) {
        const hourNo = hourNow - i
        hourly.push({ at: new Date(hourNo * HOUR_MS).toISOString(), ...hourBytes(seed, hourNo) })
      }
      // 按日：把整点按北京时间归到天，天的序列到北京时间的今天为止
      const todayNo = Math.floor((now + CST_MS) / DAY_MS)
      const daily = []
      for (let i = DAYS - 1; i >= 0; i--) {
        const dayNo = todayNo - i
        const sum = { upload: 0, download: 0, billed: 0 }
        for (let h = 0; h < 24; h++) {
          const hourNo = (dayNo * DAY_MS - CST_MS) / HOUR_MS + h
          if (hourNo > hourNow) break
          const b = hourBytes(seed, hourNo)
          sum.upload += b.upload
          sum.download += b.download
          sum.billed += b.billed
        }
        daily.push({ day: new Date(dayNo * DAY_MS).toISOString().slice(0, 10), ...sum })
      }
      ctx.send(200, { daily, hourly })
    },
  }
}
