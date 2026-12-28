import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { z } from 'zod'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import './shop.css'
import { ShopPage } from './ShopPage'

// 分销分站的入口（vite --mode shop 构建成一个自带脚本与样式的 shop.html，见 vite.config.ts）。
// 蓝白配色写死在 shop.css，不读站点主题、不跟系统深色（shop.html 的 data-theme="light"）。
// 页面 CSP 没有 unsafe-eval：zod 关掉 JIT（同 core/api.ts）
z.config({ jitless: true })

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <ShopPage />
  </StrictMode>,
)
