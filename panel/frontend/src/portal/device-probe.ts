import { useEffect } from 'react'
import { noContent } from '../core/api'
import { useApi } from '../shell/runtime'

// 设备特征上报（2026-11-10 第 3 批 d）：登录后的外框挂上时报一次平台、屏幕、核数、时区，
// 后台「关联团伙」只在「同设备 + 同来源 IP」时把账号连起来。只是线索：失败不打扰用户、不重试，
// 不存任何东西（同一页面加载里只报一次，后端按账号每小时 10 次限流）。

export interface DeviceTraits {
  platform: string
  screen: string
  cores: number
  timezone: string
}

interface DeviceEnv {
  navigator: { platform?: string; hardwareConcurrency?: number }
  screen: { width: number; height: number }
  devicePixelRatio: number
  timezone: () => string
}

const browserEnv = (): DeviceEnv => ({
  navigator: window.navigator,
  screen: window.screen,
  devicePixelRatio: window.devicePixelRatio,
  timezone: () => Intl.DateTimeFormat().resolvedOptions().timeZone,
})

/** 按后端 deviceKey 的格式收集：平台去掉不认的字符、屏幕「宽x高@倍率」（倍率 1 不写）、时区取 IANA 名 */
export function collectDevice(env: DeviceEnv = browserEnv()): DeviceTraits {
  const platform = (env.navigator.platform ?? '').replace(/[^A-Za-z0-9 ._()/-]/g, '').slice(0, 32)
  const w = Math.round(env.screen.width)
  const h = Math.round(env.screen.height)
  const dpr = Math.round((env.devicePixelRatio || 1) * 100) / 100
  const screen = w >= 10 && h >= 10 && w < 100000 && h < 100000 ? `${w}x${h}${dpr !== 1 ? `@${dpr}` : ''}` : ''
  const coresRaw = env.navigator.hardwareConcurrency ?? 0
  const cores = Number.isInteger(coresRaw) && coresRaw > 0 && coresRaw <= 1024 ? coresRaw : 0
  let timezone: string
  try {
    timezone = env.timezone()
  } catch {
    timezone = ''
  }
  if (!/^[A-Za-z0-9_+/-]{0,64}$/.test(timezone)) timezone = ''
  return { platform, screen, cores, timezone }
}

let reported = false

/** 外框挂上后报一次（同一页面加载只报一次） */
export function useDeviceProbe(): void {
  const api = useApi()
  useEffect(() => {
    if (reported) return
    reported = true
    const traits = collectDevice()
    if (!traits.platform && !traits.screen && !traits.cores && !traits.timezone) return
    void api.post('v1/me/device', noContent, { body: traits }).catch(() => {})
  }, [api])
}
