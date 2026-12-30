import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import { applyBlueTheme } from '../blue-theme'
import { detectDevice } from '../screens/common/clients'
import { ImportPage } from './ImportPage'
import { inAppBrowser, readData } from './logic'

// 订阅导入页的入口（vite --mode import 构建成一个自带脚本与样式的 import.html，见 vite.config.ts）。
// 订阅域名上 nginx 只放行拉取路径，所以页面不能引任何外部文件：字体用系统字体，图标内联。
// 蓝色主题与深浅色见 ../blue-theme.ts（分站共用同一份）。
applyBlueTheme()

async function load(): Promise<unknown> {
  const text = document.getElementById('import-data')?.textContent ?? ''
  try {
    return JSON.parse(text)
  } catch {
    // 开发期（vite serve 的用户端，地址 /import/import.html?s=<场景>）没有服务端填数据，用夹具
    if (import.meta.env.DEV) return (await import('../../../dev/import-page')).importFixture(new URLSearchParams(location.search).get('s'))
    return {}
  }
}

void load().then((raw) => {
  const data = readData(raw)
  document.title = data.title ? `${data.title} · 添加到 App` : '添加到 App'
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <ImportPage data={data} here={detectDevice(navigator.userAgent, navigator.maxTouchPoints)} inApp={inAppBrowser(navigator.userAgent)} />
    </StrictMode>,
  )
})
