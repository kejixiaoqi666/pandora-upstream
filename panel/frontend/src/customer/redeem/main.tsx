import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '../../styles/tokens.css'
import '../../styles/roles.css'
import '../../styles/base.css'
import { brandDerived, darkBrandTokens } from '../../styles/brand-palette'
import { RedeemPage } from './RedeemPage'

// 礼品卡兑换页的入口（vite --mode redeem 构建成一个自带脚本与样式的 redeem.html，见 vite.config.ts）。
// 兑换站可以是单独的域名、引不到 /assets/，所以页面不引任何外部文件；跟随系统的深浅色。
// 所有分销商共用：主色用中性深灰，不跟后台主题、不带任何分销商的品牌色。
const root = document.documentElement
root.dataset.theme = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'

const REDEEM_BRAND = '#1f2937' // 固定色：中性深灰，白字对比 ≥ 4.5:1
const brandTokens: Record<string, string> =
  root.dataset.theme === 'dark'
    ? (darkBrandTokens(REDEEM_BRAND) ?? {})
    : {
        '--brand': REDEEM_BRAND,
        '--brand-hover': '#111827', // 固定色
        '--brand-ink': '#111827', // 固定色
        '--brand-soft': '#e5e7eb', // 固定色
        '--brand-tint': '#f3f4f6', // 固定色
        '--on-brand': '#ffffff', // 固定色
        '--bg': '#f4f5f7', // 固定色：中性浅灰底
        ...brandDerived(REDEEM_BRAND, '#f4f5f7'),
      }
for (const [name, value] of Object.entries(brandTokens)) root.style.setProperty(name, value)

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RedeemPage />
  </StrictMode>,
)
