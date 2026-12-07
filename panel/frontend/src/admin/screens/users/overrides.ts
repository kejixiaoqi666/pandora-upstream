import { GiB, QUOTA_MAX_BYTES } from './sub-edit'

// 一份订阅的长期覆盖（每期流量、限速，Go 迁移 00135、subscription service/overrides.go）在后台「调整」表单里的输入口径

const TRAFFIC_MSG = '每期流量须在 0 到 10 TiB 之间'
const SPEED_MSG = '限速须在 0.001 到 10000 Mbps 之间'
const MAX_KBPS = 10_000_000

/** 每期流量输入（GiB，可带小数，必填）→ 字节；越界或不合法 → { error }（同后端文案） */
export function parseTrafficGiB(v: string): { bytes: number } | { error: string } {
  const text = v.trim()
  if (!/^\d+(\.\d+)?$/.test(text)) return { error: TRAFFIC_MSG }
  const bytes = Math.round(Number(text) * GiB)
  if (!Number.isSafeInteger(bytes) || bytes > QUOTA_MAX_BYTES) return { error: TRAFFIC_MSG }
  return { bytes }
}

/** 限速输入（Mbps，可带小数，必填、大于 0；不限速用按钮）→ kbps（四舍五入到整数，至少 1） */
export function parseSpeedKbps(v: string): { kbps: number } | { error: string } {
  const text = v.trim()
  if (!/^\d+(\.\d+)?$/.test(text)) return { error: SPEED_MSG }
  const kbps = Math.round(Number(text) * 1000)
  if (!Number.isSafeInteger(kbps) || kbps < 1 || kbps > MAX_KBPS) return { error: SPEED_MSG }
  return { kbps }
}
