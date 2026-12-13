import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import { RedeemPage } from './RedeemPage'

// 礼品卡兑换页的入口（vite --mode redeem 构建成一个自带脚本与样式的 redeem.html，见 vite.config.ts）。
// 无品牌：不读站点主题，跟随系统深浅色，用设计令牌的默认色。
document.documentElement.dataset.theme = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RedeemPage />
  </StrictMode>,
)
