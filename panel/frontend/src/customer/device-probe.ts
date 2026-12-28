import { noContent, type ApiClient } from '../core/api'

// 设备特征上报（identity 的 POST v1/me/device，只给后台「关联团伙」用）：登录后的外框挂上时静默报一次。
// 开关 security.device_probe 关着时后端回 503、不落库；前端不知道开关状态，任何失败（503、429、断网）都吞掉，不提示、不重试。
// 字段先按 Go 的 deviceKey 校验口径整理，不合规的那项留空，不让整条 422。

export interface DeviceReport {
  platform: string
  screen: string
  cores: number
  timezone: string
}

export interface DeviceEnv {
  platform?: string
  width?: number
  height?: number
  dpr?: number
  cores?: number
  timezone?: string
}

const TZ_RE = /^[A-Za-z0-9_+/-]{0,64}$/

/** 屏幕串「长边x短边[@倍率]」：手机横竖屏会对调宽高，按长短边写同一台设备才是同一个串；倍率 1 不写。 */
function screenOf(width?: number, height?: number, dpr?: number): string {
  if (!Number.isFinite(width) || !Number.isFinite(height)) return ''
  const a = Math.round(width as number)
  const b = Math.round(height as number)
  const long = Math.max(a, b)
  const short = Math.min(a, b)
  if (short < 10 || long > 99_999) return ''
  // eslint-disable-next-line no-restricted-syntax -- 上报给后端比对的设备特征，不是给人看的数字
  const ratio = Number.isFinite(dpr) && (dpr as number) > 0 ? Number((dpr as number).toFixed(2)) : 1
  return ratio === 1 || ratio >= 100 ? `${long}x${short}` : `${long}x${short}@${ratio}`
}

/** 整理成后端收的形状；四项都取不到时回 null（后端会拒「没有可记的设备特征」，不必发）。 */
export function deviceReport(env: DeviceEnv): DeviceReport | null {
  const platform = (env.platform ?? '').replace(/[^A-Za-z0-9 ._()/-]/g, '').trim().slice(0, 32).trim()
  const screen = screenOf(env.width, env.height, env.dpr)
  const cores = Number.isFinite(env.cores) ? Math.min(1024, Math.max(0, Math.trunc(env.cores as number))) : 0
  const tz = (env.timezone ?? '').trim()
  const timezone = TZ_RE.test(tz) ? tz : ''
  if (!platform && !screen && !cores && !timezone) return null
  return { platform, screen, cores, timezone }
}

function readEnv(): DeviceEnv {
  const nav = navigator as Navigator & { userAgentData?: { platform?: string } }
  let timezone: string | undefined
  try {
    // eslint-disable-next-line no-restricted-syntax -- 只读浏览器的时区名用来上报，不格式化时间
    timezone = Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    timezone = undefined
  }
  return {
    platform: nav.platform || nav.userAgentData?.platform,
    width: window.screen?.width,
    height: window.screen?.height,
    dpr: window.devicePixelRatio,
    cores: nav.hardwareConcurrency,
    timezone,
  }
}

export function reportDevice(api: ApiClient): void {
  const body = deviceReport(readEnv())
  if (!body) return
  api.post('v1/me/device', noContent, { body }).catch(() => {})
}
