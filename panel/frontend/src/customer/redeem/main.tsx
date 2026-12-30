import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import { applyBlueTheme } from '../blue-theme'
import { RedeemPage } from './RedeemPage'

// 礼品卡兑换页的入口（vite --mode redeem 构建成一个自带脚本与样式的 redeem.html，见 vite.config.ts）。
// 不显示站点名与 Logo；配色同订阅导入页与分站，是同一份蓝色主题（../blue-theme.ts，跟随系统深浅色）。
applyBlueTheme()

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RedeemPage />
  </StrictMode>,
)
