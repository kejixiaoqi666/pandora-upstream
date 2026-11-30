import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, waitFor } from 'storybook/test'
import { Flag, Region } from './Region'
import css from './DisplayRules.module.css'

const meta = {
  title: '显示规范/Region 地区',
  component: Region,
  args: { code: 'MY', city: '吉隆坡' },
} satisfies Meta<typeof Region>

export default meta
type Story = StoryObj<typeof meta>

/** 旗帜真的画出来了：雪碧图解析失败时 <use> 是 0×0，只剩边框 */
export const 默认: Story = {
  play: async ({ canvasElement }) => {
    const use = canvasElement.querySelector('use')!
    await waitFor(() => expect(use.getBBox().width).toBeGreaterThan(0), { timeout: 3000 })
  },
}
export const 香港区旗: Story = { args: { code: 'HK', city: '葵涌' } }
export const 澳门区旗: Story = { args: { code: 'MO', city: '氹仔' } }

/** 台湾不放旗：同宽空位，文字与上下行对齐 */
export const 台湾不放旗: Story = {
  args: { code: 'TW', city: '台北' },
  play: async ({ canvasElement }) => {
    expect(canvasElement.querySelector('use')).toBeNull()
    expect(canvasElement.querySelector('[data-flag="none"]')).not.toBeNull()
  },
}

export const 识别不出: Story = { args: { code: 'Malaysia Kuala Lumpur', city: null } }

/** 一列里混着几种情况：旗和代码各自对齐 */
export const 一列对齐: Story = {
  render: () => (
    <ul className={css.rows}>
      {['MY', 'HK', 'TW', 'MO', 'SG', 'JP', 'US', 'DE', null].map((c, i) => (
        <li key={i}>
          <Region code={c} />
        </li>
      ))}
    </ul>
  ),
}

/** 雪碧图里的旗：页面第一次画出旗帜时才取这个文件，之后走缓存 */
export const 旗帜一览: Story = {
  tags: ['!test'],
  render: () => (
    <div className={css.chip} style={{ flexWrap: 'wrap', maxWidth: 720, fontSize: 24 }}>
      {['CN', 'HK', 'MO', 'TW', 'JP', 'KR', 'SG', 'MY', 'TH', 'VN', 'ID', 'PH', 'IN', 'AE', 'TR', 'DE', 'GB', 'FR', 'NL', 'US', 'CA', 'BR', 'AU', 'NZ', 'ZA'].map((c) => (
        <span key={c} className={css.chip} title={c}>
          <Flag code={c} />
          <span className={css.mono}>{c}</span>
        </span>
      ))}
    </div>
  ),
}
