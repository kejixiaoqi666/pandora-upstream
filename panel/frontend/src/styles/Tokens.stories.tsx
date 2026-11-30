import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect } from 'storybook/test'
import { ADMIN_OVERRIDES, ADMIN_RADIUS, COLOR_TOKENS, RADIUS_SCALE, ROLE_TOKENS, SPACE_SCALE, TYPE_SCALE, normalizeCssValue } from './design-tokens'

// ---------------------------------------------------------------------------
// 浏览器算出的令牌值与 design-tokens.ts 的定义一致（原 showcase 的核对，搬到 test-storybook 里跑）：
// 两个入口 × 浅深两种主题，逐个比 getComputedStyle(<html>) 的值。tests/tokens.test.ts 比的是 CSS 文本，
// 这里比浏览器实际生效的值，能抓到选择器优先级写错、键被别的块覆盖这类问题。
// ---------------------------------------------------------------------------
type App = 'customer' | 'admin'
type Theme = 'light' | 'dark'

function mismatches(app: App, theme: Theme): string[] {
  const computed = getComputedStyle(document.documentElement)
  const value = (name: string) => normalizeCssValue(computed.getPropertyValue(name))
  const expectations = [
    ...COLOR_TOKENS.map((t) => ({ name: t.name, expected: normalizeCssValue(t[theme]) })),
    ...[...SPACE_SCALE, ...RADIUS_SCALE].map((t) => ({ name: t.name, expected: t.value })),
  ].map((e) => {
    // 后台在全局令牌上有覆盖（roles.css 的 html[data-app='admin']），照覆盖值核对
    const r = ADMIN_RADIUS.find((x) => x.name === e.name)
    if (app === 'admin' && r) return { name: e.name, expected: r.value }
    const o = app === 'admin' ? ADMIN_OVERRIDES.find((x) => x.name === e.name) : undefined
    return o ? { name: e.name, expected: normalizeCssValue(theme === 'dark' ? o.dark : o.light) } : e
  })
  expectations.push(
    ...TYPE_SCALE.map((t) => ({ name: `--fs-${t.name}`, expected: t.size })),
    // 角色令牌引用别的令牌：期望值里每个 var(--x) 换成浏览器算出的 --x 再比（浏览器会解析嵌在渐变、color-mix 里的 var）
    ...ROLE_TOKENS.map((t) => ({ name: t.name, expected: normalizeCssValue(t[app].replace(/var\((--[\w-]+)\)/g, (_, ref: string) => value(ref))) })),
  )
  return expectations.filter(({ name, expected }) => value(name) !== expected).map(({ name, expected }) => `${app}/${theme} ${name}: ${value(name)} ≠ ${expected}`)
}

const meta = {
  title: '设计规范/令牌核对',
  tags: ['!autodocs'],
} satisfies Meta

export default meta
type Story = StoryObj<typeof meta>

export const 浏览器算出的值与定义一致: Story = {
  render: () => <p>两个入口 × 浅深两种主题，逐个比对浏览器算出的令牌值与 design-tokens.ts 的定义。</p>,
  play: async () => {
    const root = document.documentElement
    const before = { app: root.getAttribute('data-app'), theme: root.getAttribute('data-theme') }
    // 品牌色样例写在 <html style> 上，会盖掉品牌色令牌：核对时先摘掉
    const inline = root.getAttribute('style')
    root.removeAttribute('style')
    const found: string[] = []
    try {
      for (const app of ['customer', 'admin'] as const) {
        for (const theme of ['light', 'dark'] as const) {
          root.setAttribute('data-app', app)
          root.setAttribute('data-theme', theme)
          found.push(...mismatches(app, theme))
        }
      }
    } finally {
      if (before.app) root.setAttribute('data-app', before.app)
      if (before.theme) root.setAttribute('data-theme', before.theme)
      if (inline) root.setAttribute('style', inline)
    }
    expect(found).toEqual([])
  },
}
