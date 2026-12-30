import { brandDerived, darkBrandTokens } from '../styles/brand-palette'

// 分销商发给客户看的蓝色主题：订阅导入页（import/）、分销分站（shop/）与礼品卡兑换页（redeem/）都只从这里取，不各写一份色值。
// 三页的长相规范在 .agents/rules/design-spec-blue.md。
// 三页都是整页下发的单页，和用户端不同源、读不到用户端存的主题，跟随系统的深浅色。
// 只改这三页的品牌令牌：用户端其他页面照旧跟后台主题。
// 主题色是蓝（导入页 xiaobai 12-08 定；分站是分销商提的「蓝白吧，这种风格」，12-30 统一成导入页这套）。
// 取 #2563eb 而不是更浅的 #3b82f6：按钮白字要 ≥ 4.5:1（界面守卫 text-contrast），#3b82f6 只有 3.7:1。
// 深色组与 deep / mark / line 用主题编辑器同一个派生函数算，不手写。
const BLUE = '#2563eb' // 固定色
const BLUE_BG = '#f3f4f7' // 固定色：偏蓝的灰底，和蓝色主题搭（12-08 定）

/** 按系统深浅色定 data-theme，再经 CSSOM 把蓝色品牌令牌写到 <html>（入口页 CSP 不许内联样式） */
export function applyBlueTheme(): void {
  const root = document.documentElement
  root.dataset.theme = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  const tokens: Record<string, string> =
    root.dataset.theme === 'dark'
      ? (darkBrandTokens(BLUE) ?? {})
      : {
          '--brand': BLUE,
          '--brand-hover': '#1d4ed8', // 固定色
          '--brand-ink': '#1e40af', // 固定色
          '--brand-soft': '#dbe8fd', // 固定色
          '--brand-tint': '#f1f6fe', // 固定色
          '--on-brand': '#ffffff', // 固定色
          '--bg': BLUE_BG,
          ...brandDerived(BLUE, BLUE_BG),
        }
  for (const [name, value] of Object.entries(tokens)) root.style.setProperty(name, value)
}
