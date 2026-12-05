// ---------------------------------------------------------------------------
// 服务端首页片段：用户端入口页由面板在 <div id="root"> 之前输出一段首页（站点名、介绍、套餐、常见问题），
// 模板在 panel/internal/pkg/webapp/home.go，样式在 home.css。片段与 React 树是兄弟节点，React 只管它显不显：
// <html data-home="off"> 时藏起来（core/theme-boot.js 首帧前按令牌与地址先打一次，App 挂载后按登录状态与地址再定）。
// 首页开关关着时没有片段，用户端照旧直接给登录页；本地 vite dev 缺省也没有，PANDORA_DEV_HOME=1 时由 dev/home-preview.ts 插入。
// ---------------------------------------------------------------------------
export const HOME_ELEMENT_ID = 'ph-home'
export const HOME_ATTR = 'data-home'

/** 页面里有没有服务端输出的首页片段 */
export function hasServerHome(doc: Pick<Document, 'getElementById'> = document): boolean {
  return doc.getElementById(HOME_ELEMENT_ID) !== null
}

/** 藏起或露出首页片段 */
export function setHomeHidden(hidden: boolean, root: Pick<Element, 'setAttribute' | 'removeAttribute'> = document.documentElement): void {
  if (hidden) root.setAttribute(HOME_ATTR, 'off')
  else root.removeAttribute(HOME_ATTR)
}

/** 按 UA 猜访客的设备，对上「下载 App」页签的 data-os（home_render.go 的 homePlatforms）；同 screens/common/clients.ts 的 detectDevice */
export function homeOS(ua: string, touchPoints = 0): string {
  if (/iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && touchPoints > 1)) return 'ios'
  if (/Android/.test(ua)) return 'android'
  if (/Windows/.test(ua)) return 'win'
  return 'mac'
}

/**
 * 首页片段的渐进增强（没有脚本时片段照样能用）：
 * - 「下载 App」默认选中访客这台设备的页签（片段里缺省选第一个）；
 * - 顶栏锚点（#ph-plans 等）只滚动、不改地址：用户端是 hash 路由，地址变成 #ph-… 会被当成别的页面、藏掉首页。
 */
export function enhanceHome(doc: Document = document, nav: Pick<Navigator, 'userAgent' | 'maxTouchPoints'> = navigator): void {
  const home = doc.getElementById(HOME_ELEMENT_ID)
  if (!home) return
  const tab = home.querySelector<HTMLInputElement>(`input[data-os="${homeOS(nav.userAgent, nav.maxTouchPoints)}"]`)
  if (tab) tab.checked = true
  home.addEventListener('click', (e) => {
    const id = (e.target as Element).closest?.('a[href^="#ph-"]')?.getAttribute('href')
    const to = id && doc.getElementById(id.slice(1))
    if (!to) return
    e.preventDefault()
    to.scrollIntoView({ behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })
  })
}
