import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect } from 'storybook/test'
import {
  BODY_LEADING,
  COLOR_TOKENS,
  DENSITIES,
  DENSITY_ROLE_TOKENS,
  MOTION_EASE,
  MOTION_TOKENS,
  RADIUS_SCALE,
  ROLE_TOKENS,
  SPACE_SCALE,
  TYPE_SCALE,
  normalizeCssValue,
  type Density,
} from './design-tokens'

// ---------------------------------------------------------------------------
// 浏览器算出的令牌值与 design-tokens.ts 的定义一致（原 showcase 的核对，搬到 test-storybook 里跑）：
// 两种密度 × 浅深两种主题，逐个比 getComputedStyle(<html>) 的值。tests/tokens.test.ts 比的是 CSS 文本，
// 这里比浏览器实际生效的值，能抓到选择器优先级写错、键被别的块覆盖这类问题。
// 两个入口共用一套颜色：再把 data-app 换成另一个入口核对一遍，确认颜色不随入口变。
// 减少动效的降级只能由系统设置触发（@media），这里核对的是没开减少动效时的值。
// ---------------------------------------------------------------------------
type Theme = 'light' | 'dark'

function mismatches(density: Density, theme: Theme, app: string): string[] {
  const computed = getComputedStyle(document.documentElement)
  const value = (name: string) => normalizeCssValue(computed.getPropertyValue(name))
  // 角色令牌引用别的令牌：期望值里每个 var(--x) 换成浏览器算出的 --x 再比（浏览器会解析嵌在渐变、color-mix 里的 var）
  const resolve = (raw: string) => normalizeCssValue(raw.replace(/var\((--[\w-]+)\)/g, (_, ref: string) => value(ref)))
  const expectations = [
    ...COLOR_TOKENS.map((t) => ({ name: t.name, expected: normalizeCssValue(t[theme]) })),
    ...[...SPACE_SCALE, ...RADIUS_SCALE, ...MOTION_EASE].map((t) => ({ name: t.name, expected: normalizeCssValue(t.value) })),
    ...TYPE_SCALE.map((t) => ({ name: `--fs-${t.name}`, expected: t[density] })),
    { name: '--lh-body', expected: BODY_LEADING[density] },
    ...MOTION_TOKENS.map((t) => ({ name: t.name, expected: normalizeCssValue(t[density]) })),
    ...ROLE_TOKENS.map((t) => ({ name: t.name, expected: resolve(t.value) })),
    ...DENSITY_ROLE_TOKENS.map((t) => ({ name: t.name, expected: resolve(t[density]) })),
  ]
  return expectations
    .filter(({ name, expected }) => value(name) !== expected)
    .map(({ name, expected }) => `${app}/${density}/${theme} ${name}: ${value(name)} ≠ ${expected}`)
}

const meta = {
  title: '设计规范/令牌核对',
  tags: ['!autodocs'],
} satisfies Meta

export default meta
type Story = StoryObj<typeof meta>

export const 浏览器算出的值与定义一致: Story = {
  render: () => <p>两种密度 × 浅深两种主题 × 两个入口，逐个比对浏览器算出的令牌值与 design-tokens.ts 的定义。</p>,
  play: async () => {
    const root = document.documentElement
    const before = ['data-density', 'data-theme', 'data-app'].map((k) => [k, root.getAttribute(k)] as const)
    // 品牌色样例写在 <html style> 上，会盖掉品牌色令牌：核对时先摘掉
    const inline = root.getAttribute('style')
    root.removeAttribute('style')
    const found: string[] = []
    try {
      for (const app of ['customer', 'admin']) {
        for (const density of DENSITIES) {
          for (const theme of ['light', 'dark'] as const) {
            root.setAttribute('data-app', app)
            root.setAttribute('data-density', density)
            root.setAttribute('data-theme', theme)
            found.push(...mismatches(density, theme, app))
          }
        }
      }
    } finally {
      for (const [k, v] of before) if (v) root.setAttribute(k, v)
      if (inline) root.setAttribute('style', inline)
    }
    expect(found).toEqual([])
  },
}
