import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import { brandDerived, darkBrandTokens } from '../../styles/brand-palette'
import { detectDevice } from '../screens/common/clients'
import { ImportPage } from './ImportPage'
import { inAppBrowser, readData } from './logic'

// 订阅导入页的入口（vite --mode import 构建成一个自带脚本与样式的 import.html，见 vite.config.ts）。
// 订阅域名上 nginx 只放行拉取路径，所以页面不能引任何外部文件：字体用系统字体，图标内联。
// 订阅域名与用户端不同源、读不到用户端存的主题，跟随系统的深浅色。
const root = document.documentElement
root.dataset.theme = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'

// 导入页的主题色是蓝（xiaobai 12-08 定），只改这一页的品牌令牌：用户端其他页面照旧跟后台主题。
// 取 #2563eb 而不是更浅的 #3b82f6：按钮白字要 ≥ 4.5:1（界面守卫 text-contrast），#3b82f6 只有 3.7:1。
// 深色组与 deep / mark / line 用主题编辑器同一个派生函数算，不手写。
const IMPORT_BRAND = '#2563eb' // 固定色
const brandTokens: Record<string, string> =
  root.dataset.theme === 'dark'
    ? (darkBrandTokens(IMPORT_BRAND) ?? {})
    : {
        '--brand': IMPORT_BRAND,
        '--brand-hover': '#1d4ed8', // 固定色
        '--brand-ink': '#1e40af', // 固定色
        '--brand-soft': '#dbe8fd', // 固定色
        '--brand-tint': '#f1f6fe', // 固定色
        '--on-brand': '#ffffff', // 固定色
        '--bg': '#f3f4f7', // 固定色：偏蓝的灰底，和蓝色主题搭（12-08 定）
        ...brandDerived(IMPORT_BRAND, '#f3f4f7'),
      }
for (const [name, value] of Object.entries(brandTokens)) root.style.setProperty(name, value)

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
