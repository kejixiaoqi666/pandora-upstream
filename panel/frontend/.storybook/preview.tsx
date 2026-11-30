import type { Decorator, Preview } from '@storybook/react-vite'
import { useLayoutEffect } from 'react'
import { brandDerived, darkBrandTokens } from '../src/styles/brand-palette'
import '../src/styles/index.css'
import { ToastProvider } from '../src/ui'

// ---------------------------------------------------------------------------
// 工具栏三个开关，都只写 <html> 上的属性或变量，和两个入口在运行时一样：
// - 密度（舒适 / 紧凑）：<html data-density>，字号、尺寸、动效都按它取值（D1）。入口 <html data-app>
//   跟着密度写（舒适 = 用户端、紧凑 = 管理后台），只剩少数入口专属的样式（如 Toast 的用户端窄屏上移）读它。
// - 主题（浅 / 深）：<html data-theme>。
// - 品牌色（默认 / 自定义样例）：像用户端换主题那样在 <html> 上覆盖品牌色令牌；深色组由 brand-palette 推。
// ---------------------------------------------------------------------------
const SAMPLE_BRAND = '#2f5fd0'
const SAMPLE_LIGHT: Record<string, string> = {
  '--brand': SAMPLE_BRAND,
  '--brand-hover': '#254db0',
  '--brand-ink': '#1d3a85',
  '--brand-soft': '#dfe6f7',
  '--brand-tint': '#f3f6fc',
}
const BRAND_KEYS = new Set<string>()

function applyBrand(root: HTMLElement, brand: string, theme: string) {
  for (const key of BRAND_KEYS) root.style.removeProperty(key)
  BRAND_KEYS.clear()
  if (brand !== 'sample') return
  const tokens =
    theme === 'dark'
      ? (darkBrandTokens(SAMPLE_BRAND) ?? {})
      : { ...SAMPLE_LIGHT, ...brandDerived(SAMPLE_BRAND, getComputedStyle(root).getPropertyValue('--bg').trim() || '#ffffff') }
  for (const [key, value] of Object.entries(tokens)) {
    root.style.setProperty(key, value)
    BRAND_KEYS.add(key)
  }
}

const WithRoot: Decorator = (Story, context) => {
  const { density, theme, brand } = context.globals as Record<string, string>
  useLayoutEffect(() => {
    const root = document.documentElement
    root.setAttribute('data-density', density ?? 'compact')
    root.setAttribute('data-app', density === 'comfortable' ? 'customer' : 'admin')
    root.setAttribute('data-theme', theme ?? 'light')
    root.setAttribute('lang', 'zh-CN')
    applyBrand(root, brand ?? 'default', theme ?? 'light')
  }, [density, theme, brand])
  return (
    <ToastProvider>
      <Story />
    </ToastProvider>
  )
}

const preview: Preview = {
  decorators: [WithRoot],
  globalTypes: {
    density: {
      description: '密度',
      toolbar: {
        title: '密度',
        icon: 'component',
        items: [
          { value: 'comfortable', title: '舒适（用户端）' },
          { value: 'compact', title: '紧凑（管理后台）' },
        ],
        dynamicTitle: true,
      },
    },
    theme: {
      description: '主题',
      toolbar: {
        title: '主题',
        icon: 'mirror',
        items: [
          { value: 'light', title: '浅色' },
          { value: 'dark', title: '深色' },
        ],
        dynamicTitle: true,
      },
    },
    brand: {
      description: '品牌色',
      toolbar: {
        title: '品牌色',
        icon: 'paintbrush',
        items: [
          { value: 'default', title: '默认' },
          { value: 'sample', title: '自定义样例（蓝）' },
        ],
        dynamicTitle: true,
      },
    },
  },
  initialGlobals: { density: 'compact', theme: 'light', brand: 'default' },
  parameters: {
    layout: 'padded',
    controls: { expanded: true },
    // 无障碍检查不过即让 test-storybook 失败
    a11y: { test: 'error' },
    options: {
      storySort: { order: ['设计规范', '显示规范', '确认', '基础组件'] },
    },
  },
  tags: ['autodocs'],
}

export default preview
