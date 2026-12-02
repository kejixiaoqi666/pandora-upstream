import { useCallback, useEffect, useRef } from 'react'
import { navigate, parseHash, useHashLocation } from '../core/router'
import { resolvePage, type PageKey } from './pages'

export interface ShellRoute {
  location: ReturnType<typeof useHashLocation>
  page: PageKey
  rest: string[]
  canonical: string
  /** 「‹ 返回」：本次打开后走过站内跳转就回退一步，否则去 fallback */
  goBack: (fallback: string) => void
}

/**
 * 门户各套外框（classic 的 Shell、示例云 skins/capsule、左侧栏 skins/sidebar）共用的路由逻辑（行为与数据的公共部分在 shell-common.tsx）：
 * 解析页面、把地址改写成规范形式、换页回到顶部、记站内跳转步数给「返回」用。
 * desktop 为真时 #/me（只有手机有）落回我的套餐，胶囊外框的「更多」就是 #/me，传 false。
 */
export function useShellRoute(desktop: boolean): ShellRoute {
  const location = useHashLocation()
  const { page, rest, canonical } = resolvePage(location.path, { desktop })
  const steps = useRef(-1)

  useEffect(() => {
    steps.current += 1
  }, [location.path, location.query])

  // 外框是懒加载的：挂上前地址可能已经又变了，这次渲染的地址已过时就不改写，交给下一次渲染（同后台外框）
  useEffect(() => {
    if (location.path === canonical) return
    if (parseHash(window.location.hash).path !== location.path) return
    navigate(canonical, {
      replace: true,
      query: location.path.split('/')[1] === page ? Object.fromEntries(location.query) : undefined,
    })
  }, [location, canonical, page])

  useEffect(() => {
    window.scrollTo(0, 0)
  }, [location.path])

  const goBack = useCallback((fallback: string) => {
    if (steps.current > 0) window.history.back()
    else navigate(fallback)
  }, [])

  return { location, page, rest, canonical, goBack }
}
